CHECK_QUEUE_TICKET=""
CHECK_QUEUE_HELD_HOLDER=""
CHECK_QUEUE_HELD_FD=0

check_queue_dir() {
    printf '%s' "${CHECK_QUEUE_DIR:-${XDG_CACHE_HOME:-$HOME/.cache}/agents-manager/check-queue}"
}

check_queue_who() {
    if [ -n "${CHECK_QUEUE_WHO:-}" ]; then
        printf '%s' "${CHECK_QUEUE_WHO}"
    elif [ -n "${AM_AGENT_NAME:-}" ]; then
        printf '%s' "${AM_AGENT_NAME}"
    else
        basename "${ROOT:-$(pwd)}"
    fi
}

check_queue_try_flock_fd() {
    local fd="$1"
    if [ "${CHECK_QUEUE_FORCE_PY_FLOCK:-0}" != 1 ] && command -v flock >/dev/null 2>&1; then
        flock -n "$fd"
        return $?
    fi
    python3 -c '
import errno, fcntl, sys
try:
    fcntl.flock(int(sys.argv[1]), fcntl.LOCK_EX | fcntl.LOCK_NB)
except OSError as e:
    sys.exit(1 if e.errno in (errno.EACCES, errno.EAGAIN) else 2)
' "$fd" >/dev/null 2>&1
}

check_queue_unlock_fd() {
    local fd="$1"
    if [ "${CHECK_QUEUE_FORCE_PY_FLOCK:-0}" != 1 ] && command -v flock >/dev/null 2>&1; then
        flock -u "$fd" 2>/dev/null || true
        return 0
    fi
    python3 -c '
import fcntl, sys
try:
    fcntl.flock(int(sys.argv[1]), fcntl.LOCK_UN)
except OSError:
    pass
' "$fd" >/dev/null 2>&1 || true
}

check_queue_read_holder() {
    local file="$1" line=""
    if [ -r "$file" ]; then
        IFS= read -r line <"$file" || true
    fi
    printf '%s' "$line"
}

check_queue_release() {
    if [ -n "${CHECK_QUEUE_TICKET:-}" ]; then
        /bin/rm -f "${CHECK_QUEUE_TICKET}" 2>/dev/null || true
        exec 7>&-
        CHECK_QUEUE_TICKET=""
    fi
    if [ -n "${CHECK_QUEUE_HELD_HOLDER:-}" ]; then
        local cur_pid=""
        cur_pid="$(awk -F'\t' 'NR==1 {print $2}' "${CHECK_QUEUE_HELD_HOLDER}" 2>/dev/null || true)"
        if [ "$cur_pid" = "$$" ]; then
            /bin/rm -f "${CHECK_QUEUE_HELD_HOLDER}" 2>/dev/null || true
        fi
        CHECK_QUEUE_HELD_HOLDER=""
    fi
    if [ "${CHECK_QUEUE_HELD_FD:-0}" = 1 ]; then
        check_queue_unlock_fd 9
        exec 9>&-
        CHECK_QUEUE_HELD_FD=0
    fi
}

check_queue_ticket_alive() {
    local tfile="$1" rc=0
    (
        exec 8>>"$tfile" || exit 1
        if check_queue_try_flock_fd 8; then
            check_queue_unlock_fd 8
            exit 1
        fi
        exit 0
    ) 2>/dev/null || rc=$?
    return "$rc"
}

check_queue_acquire_heavy() {
    local dir tickets_dir meta_lock seq_file heavy_lock heavy_holder who timeout interval
    local seq=0 next_seq=1 tname my_ticket start waited=0 last_msg="" tries=0
    dir="$(check_queue_dir)"
    tickets_dir="${dir}/tickets"
    meta_lock="${dir}/meta.lock"
    seq_file="${dir}/seq"
    heavy_lock="${dir}/heavy.lock"
    heavy_holder="${dir}/heavy.holder"
    who="$(check_queue_who)"
    timeout="${CHECK_QUEUE_TIMEOUT:-${CHECK_LOAD_TIMEOUT:-1800}}"
    interval="${CHECK_QUEUE_INTERVAL:-1}"

    mkdir -p "$tickets_dir"

    exec 8>>"$meta_lock"
    while ! check_queue_try_flock_fd 8; do
        tries=$((tries + 1))
        if [ "$tries" -ge 500 ]; then
            exec 8>&-
            echo "check-queue: 無法取得排隊序號鎖（meta.lock），放棄執行" >&2
            return 124
        fi
        sleep 0.02
    done
    if [ -r "$seq_file" ]; then
        IFS= read -r seq <"$seq_file" || seq=0
        case "$seq" in '' | *[!0-9]*) seq=0 ;; esac
    fi
    next_seq=$((seq + 1))
    printf '%s\n' "$next_seq" >"$seq_file"
    tname="$(printf '%010d-%s.ticket' "$next_seq" "$$")"
    my_ticket="${tickets_dir}/${tname}"
    exec 7>"$my_ticket"
    check_queue_try_flock_fd 7 || true
    printf '%s\t%s\t%s\n' "$who" "$$" "$(date +%s)" >&7
    CHECK_QUEUE_TICKET="$my_ticket"
    check_queue_unlock_fd 8
    exec 8>&-

    exec 9>>"$heavy_lock"
    start="$(date +%s)"

    while :; do
        local pos=1 tf base
        for tf in "$tickets_dir"/*.ticket; do
            [ -e "$tf" ] || continue
            base="${tf##*/}"
            if [ "$base" = "$tname" ]; then
                break
            fi
            if check_queue_ticket_alive "$tf"; then
                pos=$((pos + 1))
            else
                /bin/rm -f "$tf" 2>/dev/null || true
            fi
        done

        if [ "$pos" -eq 1 ] && check_queue_try_flock_fd 9; then
            CHECK_QUEUE_HELD_FD=1
            printf '%s\t%s\t%s\n' "$who" "$$" "$(date +%s)" >"$heavy_holder"
            CHECK_QUEUE_HELD_HOLDER="$heavy_holder"
            /bin/rm -f "$my_ticket" 2>/dev/null || true
            exec 7>&-
            CHECK_QUEUE_TICKET=""
            if [ "$waited" = 1 ]; then
                echo "check-queue: 輪到執行（${who}，pid=$$）" >&2
            fi
            return 0
        fi

        local hline hwho hpid msg elapsed
        hline="$(check_queue_read_holder "$heavy_holder")"
        hwho="$(printf '%s' "$hline" | awk -F'\t' '{print $1}')"
        hpid="$(printf '%s' "$hline" | awk -F'\t' '{print $2}')"
        [ -n "$hwho" ] || hwho="未知"
        [ -n "$hpid" ] || hpid="?"
        msg="check-queue: 排隊第 ${pos} 位（目前執行：${hwho}，pid=${hpid}；最多等 ${timeout} 秒）"
        if [ "$msg" != "$last_msg" ]; then
            echo "$msg" >&2
            last_msg="$msg"
            waited=1
        fi

        elapsed=$(($(date +%s) - start))
        if [ "$elapsed" -ge "$timeout" ]; then
            echo "check-queue: 排隊逾時（已等 ${elapsed} 秒，上限 ${timeout} 秒；目前執行：${hwho}，pid=${hpid}，排隊第 ${pos} 位）——放棄執行（exit 124）" >&2
            check_queue_release
            exec 9>&-
            return 124
        fi
        sleep "$interval"
    done
}

check_queue_acquire_quick() {
    local dir slots who timeout interval start waited=0 s lockfile holderfile elapsed
    dir="$(check_queue_dir)"
    slots="${CHECK_QUICK_SLOTS:-3}"
    who="$(check_queue_who)"
    timeout="${CHECK_QUEUE_TIMEOUT:-${CHECK_LOAD_TIMEOUT:-1800}}"
    interval="${CHECK_QUEUE_INTERVAL:-1}"

    mkdir -p "$dir"
    start="$(date +%s)"

    while :; do
        s=1
        while [ "$s" -le "$slots" ]; do
            lockfile="${dir}/quick.${s}.lock"
            holderfile="${dir}/quick.${s}.holder"
            exec 9>>"$lockfile"
            if check_queue_try_flock_fd 9; then
                CHECK_QUEUE_HELD_FD=1
                printf '%s\t%s\t%s\n' "$who" "$$" "$(date +%s)" >"$holderfile"
                CHECK_QUEUE_HELD_HOLDER="$holderfile"
                if [ "$waited" = 1 ]; then
                    echo "check-queue: 取得 quick 名額 ${s}/${slots}（${who}，pid=$$）" >&2
                fi
                return 0
            fi
            exec 9>&-
            s=$((s + 1))
        done

        if [ "$waited" = 0 ]; then
            echo "check-queue: quick 名額已滿（${slots}/${slots}），等待空位（最多等 ${timeout} 秒）……" >&2
            waited=1
        fi
        elapsed=$(($(date +%s) - start))
        if [ "$elapsed" -ge "$timeout" ]; then
            echo "check-queue: 等待 quick 名額逾時（已等 ${elapsed} 秒，上限 ${timeout} 秒；${slots}/${slots} 使用中）——放棄執行（exit 124）" >&2
            return 124
        fi
        sleep "$interval"
    done
}
