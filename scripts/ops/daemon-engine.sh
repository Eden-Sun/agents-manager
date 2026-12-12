#!/bin/bash
set -euo pipefail

SELF_DIR="$(cd "$(dirname "$0")" && pwd)"
DG_EXPLICIT_DATA=0
[ -n "${AM_DATA_DIR:-${AM_DATA:-}}" ] && DG_EXPLICIT_DATA=1
DG_EXPLICIT_PORT=0
[ -n "${AM_PORT_CHECK:-${AM_PORT_SWAP:-}}" ] && DG_EXPLICIT_PORT=1
. "${SELF_DIR}/daemon-guard.sh"
REPO="${AGM_REPO:-$HOME/project/agents-manager}"
DATA_DIR="${AM_DATA_DIR:-${AM_DATA:-$HOME/.config/agents-manager}}"
DLOG="${DAEMON_LOG:-}"
PORT="${AM_PORT_CHECK:-${AM_PORT_SWAP:-7788}}"
WAIT_SECS="${DAEMON_ENGINE_WAIT_SECS:-30}"
DIRECT="${DAEMON_ENGINE_DIRECT:-0}"
FORCE=0
PLATFORM="${AGM_OPS_PLATFORM:-$(uname -s | tr '[:upper:]' '[:lower:]')}"
PGREP_BIN="${PGREP_BIN:-pgrep}"
KILL_BIN="${KILL_BIN:-kill}"
PYTHON_BIN="${PYTHON_BIN:-python3}"
SQLITE_BIN="${SQLITE_BIN:-sqlite3}"
SYSTEMD_RUN_BIN="${SYSTEMD_RUN_BIN:-systemd-run}"
LAUNCHCTL_BIN="${LAUNCHCTL_BIN:-launchctl}"

usage() {
    cat >&2 <<'EOF'
usage:
  daemon-engine.sh status [--repo <dir>] [--data-dir <dir>] [--port <port>]
  daemon-engine.sh use <rust|go> [--data-dir <dir>]
  daemon-engine.sh rollback-rust [--repo <dir>] [--data-dir <dir>] [--port <port>] [--log <path>] [--wait <secs>] [--direct] [--force]
  daemon-engine.sh rollback-go --prev <舊 Go binary> --old-hash <sha256 前 16 碼> --old-checkout <舊 commit 的 checkout> [--force] [--repo <dir>] [--data-dir <dir>] [--port <port>] [--log <path>] [--wait <secs>] [--direct]
EOF
}

require_value() {
    if [ "$#" -lt 2 ] || [ -z "${2:-}" ]; then
        usage
        exit 2
    fi
}

[ "$#" -gt 0 ] || { usage; exit 2; }
CMD="$1"
shift

TARGET_SET=""
PREV_BIN=""
OLD_HASH=""
OLD_CHECKOUT=""
FORCE=0
SUP_DIR="${AGM_DIR:-${HOME}/.config/agents-manager/supervisor/AGM}"
if [ "${CMD}" = "use" ]; then
    [ "$#" -gt 0 ] || { usage; exit 2; }
    TARGET_SET="$1"
    shift
fi

while [ "$#" -gt 0 ]; do
    case "$1" in
        --repo) require_value "$@"; REPO="$2"; shift 2 ;;
        --data-dir) require_value "$@"; DATA_DIR="$2"; DG_EXPLICIT_DATA=1; shift 2 ;;
        --port) require_value "$@"; PORT="$2"; DG_EXPLICIT_PORT=1; shift 2 ;;
        --log) require_value "$@"; DLOG="$2"; shift 2 ;;
        --wait) require_value "$@"; WAIT_SECS="$2"; shift 2 ;;
        --direct) DIRECT=1; shift ;;
        --force) FORCE=1; shift ;;
        --prev) require_value "$@"; PREV_BIN="$2"; shift 2 ;;
        --old-hash) require_value "$@"; OLD_HASH="$2"; shift 2 ;;
        --old-checkout) require_value "$@"; OLD_CHECKOUT="$2"; shift 2 ;;
        --force) FORCE=1; shift ;;
        -h | --help) usage; exit 0 ;;
        *) echo "daemon-engine: unknown argument: $1" >&2; usage; exit 2 ;;
    esac
done

[ -n "${DLOG}" ] || DLOG="${DATA_DIR}/daemon.log"
SELECTOR="${DATA_DIR}/daemon.engine"
START_PY="${AGM_START_PY:-${SELF_DIR}/daemon-start.py}"
HEALTH_SH="${SELF_DIR}/daemon-health.sh"

read_selector() {
    if [ -L "${SELECTOR}" ]; then
        echo "daemon-engine: ${SELECTOR} 不可為 symlink" >&2
        return 1
    fi
    if [ -e "${SELECTOR}" ]; then
        if [ ! -f "${SELECTOR}" ]; then
            echo "daemon-engine: ${SELECTOR} 不是一般檔案" >&2
            return 1
        fi
        local raw
        raw="$(tr -d '[:space:]' < "${SELECTOR}")"
        if [ -n "${raw}" ]; then
            case "${raw}" in
                rust | go) printf '%s\n' "${raw}"; return 0 ;;
                *) echo "daemon-engine: ${SELECTOR} 內容無效：${raw}" >&2; return 1 ;;
            esac
        fi
    fi
    printf 'rust\n'
}

write_selector() {
    local engine="$1" tmp=""
    case "${engine}" in
        rust | go) ;;
        *) echo "daemon-engine: 無效引擎 '${engine}'（只能是 rust 或 go）" >&2; return 2 ;;
    esac
    [ ! -L "${SELECTOR}" ] || { echo "daemon-engine: ${SELECTOR} 不可為 symlink" >&2; return 1; }
    if [ -e "${SELECTOR}" ] && [ ! -f "${SELECTOR}" ]; then
        echo "daemon-engine: ${SELECTOR} 不是一般檔案" >&2
        return 1
    fi
    mkdir -p "${DATA_DIR}"
    tmp="$(mktemp "${SELECTOR}.tmp.XXXXXX")"
    printf '%s\n' "${engine}" > "${tmp}"
    mv -f "${tmp}" "${SELECTOR}"
}

escape_ere() {
    printf '%s' "$1" | sed 's/[][(){}.+*?^$|\\]/\\&/g'
}

daemon_pid_pattern() {
    local pat='^\./target/release/agents-managerd( serve|-go( .*)?)$'
    if [ -n "${AM_RUST_BIN:-}" ]; then
        pat="${pat}|^$(escape_ere "${AM_RUST_BIN}") serve$"
    fi
    if [ -n "${AM_GO_BIN:-}" ]; then
        pat="${pat}|^$(escape_ere "${AM_GO_BIN}")( .*)?$"
    fi
    printf '%s\n' "${pat}"
}

daemon_pids() {
    "${PGREP_BIN}" -f "$(daemon_pid_pattern)" 2>/dev/null || true
}

verify_pid() {
    dg_verify "${1}" "${DATA_DIR}" "${PORT}" "${DG_EXPLICIT_DATA}" "${DG_EXPLICIT_PORT}" \
        "${REPO}/target/release/agents-managerd" "${REPO}/target/release/agents-managerd-go" \
        ${AM_RUST_BIN:+"${AM_RUST_BIN}"} ${AM_GO_BIN:+"${AM_GO_BIN}"}
}

stop_pid() {
    local pid="$1" j=0
    verify_pid "${pid}" || return 1
    "${KILL_BIN}" -TERM "${pid}" 2>/dev/null || true
    while [ "${j}" -lt "${DAEMON_STOP_WAIT_SECS:-60}" ]; do
        "${KILL_BIN}" -0 "${pid}" 2>/dev/null || return 0
        sleep 1
        j=$((j + 1))
    done
    "${KILL_BIN}" -KILL "${pid}" 2>/dev/null || true
    j=0
    while [ "${j}" -lt 5 ]; do
        "${KILL_BIN}" -0 "${pid}" 2>/dev/null || return 0
        sleep 1
        j=$((j + 1))
    done
    return 1
}

snapshot_selector() {
    SEL_SNAP=""
    if [ -e "${SELECTOR}" ]; then
        SEL_SNAP="$(mktemp "${SELECTOR}.snap.XXXXXX")"
        cp -p "${SELECTOR}" "${SEL_SNAP}"
    else
        SEL_SNAP="absent"
    fi
}

restore_selector() {
    if [ "${SEL_SNAP:-absent}" = absent ]; then
        rm -f "${SELECTOR}"
    elif [ -n "${SEL_SNAP:-}" ]; then
        cp -p "${SEL_SNAP}" "${SELECTOR}" && rm -f "${SEL_SNAP}"
    fi
}

check_rust_schema_compat() {
    local db="${DAEMON_DB:-${DATA_DIR}/agents-manager.sqlite3}"
    local db_rs="${REPO}/crates/am-base/src/db.rs"
    [ "${FORCE}" != 1 ] || return 0
    [ -f "${db}" ] && [ -f "${db_rs}" ] || return 0
    command -v "${SQLITE_BIN}" >/dev/null 2>&1 || return 0
    local max_uv db_uv
    max_uv="$("${PYTHON_BIN}" - "${db_rs}" <<'PY'
import re, sys
src = open(sys.argv[1]).read()
m = re.search(r"SCHEMA_HISTORY[^=]*=\s*&?\s*\[(.*?)^\];", src, re.S | re.M)
print(max(int(n) for n in re.findall(r"\(\s*(\d+)\s*,", m.group(1))) if m else "")
PY
)"
    db_uv="$("${SQLITE_BIN}" -readonly "${db}" "pragma user_version" 2>/dev/null || true)"
    case "${max_uv}:${db_uv}" in
        '':* | *:'' | *[!0-9:]*) return 0 ;;
    esac
    if [ "${db_uv}" -gt "${max_uv}" ]; then
        echo "daemon-engine: DB user_version=${db_uv} 高於 Rust 支援的 ${max_uv}；加 --force 才強制退回" >&2
        return 1
    fi
}

start_rust() {
    start_engine rust "${AM_RUST_BIN:-}"
}

start_engine() {
    local eng="$1" bin="$2"
    local start_args=("--engine" "${eng}" "--data-dir" "${DATA_DIR}")
    [ -n "${bin}" ] && start_args+=("--bin" "${bin}")
    [ "${eng}" = go ] && [ -n "${AM_GO_LIVE_ARGS:-}" ] && start_args+=("--live-args" "${AM_GO_LIVE_ARGS}")
    if [ "${DIRECT}" = 1 ]; then
        AM_DATA_DIR="${DATA_DIR}" "${PYTHON_BIN}" "${START_PY}" "${start_args[@]}" "${REPO}" "${DLOG}"
        return $?
    fi
    local unit="am-daemon-rollback-$$"
    if [ "${PLATFORM}" = "linux" ]; then
        [ -n "${XDG_RUNTIME_DIR:-}" ] || export XDG_RUNTIME_DIR="/run/user/$(id -u)"
        "${SYSTEMD_RUN_BIN}" --user --collect --unit="${unit}" -p Type=forking -p KillMode=process \
            -- "$(command -v "${PYTHON_BIN}" || echo "${PYTHON_BIN}")" "${START_PY}" "${start_args[@]}" "${REPO}" "${DLOG}"
    else
        "${LAUNCHCTL_BIN}" remove "${unit}" 2>/dev/null || true
        "${LAUNCHCTL_BIN}" submit -l "${unit}" -- "${PYTHON_BIN}" "${START_PY}" "${start_args[@]}" "${REPO}" "${DLOG}"
        sleep 2
        "${LAUNCHCTL_BIN}" remove "${unit}" 2>/dev/null || true
    fi
}

start_command_text() {
    local eng="$1" bin="$2"
    local args=("${PYTHON_BIN}" "${START_PY}" "--engine" "${eng}" "--data-dir" "${DATA_DIR}")
    [ -n "${bin}" ] && args+=("--bin" "${bin}")
    [ "${eng}" = go ] && [ -n "${AM_GO_LIVE_ARGS:-}" ] && args+=("--live-args" "${AM_GO_LIVE_ARGS}")
    args+=("${REPO}" "${DLOG}")
    printf '  AM_DATA_DIR=%q ' "${DATA_DIR}"
    printf '%q ' "${args[@]}"
    printf '\n'
}

rollback_health_ok() {
    bash "${HEALTH_SH}" --port "${PORT}" --data-dir "${DATA_DIR}" --engine go >/dev/null 2>&1
}

rollback_lock_held() {
    local dir="$1" pid=""
    if [ -d "${dir}/daemon-update.lock" ]; then
        pid=$(cut -d' ' -f1 "${dir}/daemon-update.lock/owner" 2>/dev/null || true)
        case "${pid}" in
            '') return 0 ;;
            *[!0-9]*) return 0 ;;
            *) kill -0 "${pid}" 2>/dev/null && return 0 ;;
        esac
    fi
    local tok
    for tok in "${dir}"/daemon-swap.lease-token.*; do
        [ -e "${tok}" ] && return 0
    done
    return 1
}

rollback_lease_check() {
    local force="$1" out
    out="$("${AGM_BIN:-agm}" lease safety --owner "${OWNER:-rollback-go}" 2>/dev/null)" || {
        printf '%s' "agm lease safety 沒有回應，daemon 健康但無法確認 bot 沒有在忙"
        return 1
    }
    printf '%s' "${out}" | "${PYTHON_BIN}" -c '
import json, sys
force = sys.argv[1] == "1"
try:
    d = json.load(sys.stdin)
except Exception:
    print("lease safety 不是有效 JSON")
    sys.exit(1)
def lst(k):
    v = d.get(k)
    return v if isinstance(v, list) else None
held = lst("held_leases")
unreadable = lst("unreadable")
if held is None or unreadable is None:
    print("lease safety 缺少 held_leases／unreadable")
    sys.exit(1)
others = [l for l in held if not (isinstance(l, dict) and l.get("own") is True)]
if others or unreadable:
    print("有其他 swap／部署持有 restart lease 或 bot 狀態讀不到（held=%d unreadable=%d），--force 不略過" % (len(others), len(unreadable)))
    sys.exit(1)
if d.get("safe") is True:
    print("安全（沒有忙碌的 bot）")
    sys.exit(0)
if not force:
    busy = [w.get("name") for w in (lst("working") or []) if isinstance(w, dict)]
    print("bot 忙碌中（working=%s delivering=%s in_flight=%s），加 --force 才會略過" % (busy, lst("delivering"), lst("in_flight")))
    sys.exit(1)
print("--force 略過忙碌的 bot（working／delivering／in_flight）")
' "${force}"
}

case "${CMD}" in
    status)
        cfg="$(read_selector)"
        pids="$(daemon_pids | tr '\n' ' ' | sed 's/[[:space:]]*$//')"
        health=down
        if bash "${HEALTH_SH}" --port "${PORT}" --data-dir "${DATA_DIR}" >/dev/null 2>&1; then
            health=ok
        fi
        printf 'configured=%s pids=%s health=%s\n' "${cfg}" "${pids:-none}" "${health}"
        ;;
    use | set)
        write_selector "${TARGET_SET}"
        printf 'configured=%s\n' "${TARGET_SET}"
        ;;
    rollback-rust | rust)
        RUST_BIN="${AM_RUST_BIN:-${REPO}/target/release/agents-managerd}"
        [ -f "${RUST_BIN}" ] && [ -x "${RUST_BIN}" ] || {
            echo "daemon-engine: 找不到可執行的 Rust binary：${RUST_BIN}" >&2
            exit 1
        }
        [ -r "${START_PY}" ] || {
            echo "daemon-engine: 找不到 ${START_PY}" >&2
            exit 1
        }
        check_rust_schema_compat
        PIDS="$(daemon_pids)"
        for p in ${PIDS}; do
            verify_pid "${p}" || {
                echo "daemon-engine: 守門拒絕 pid ${p}；沒有改選擇檔、沒有停任何 daemon" >&2
                exit 1
            }
        done
        snapshot_selector
        write_selector rust || { restore_selector; exit 1; }
        for p in ${PIDS}; do
            stop_pid "${p}" || {
                restore_selector
                echo "daemon-engine: 無法停止既有 daemon pid ${p}；選擇檔已還原" >&2
                exit 1
            }
        done
        if [ "${SEL_SNAP}" != absent ]; then rm -f "${SEL_SNAP}"; fi
        start_rust
        i=0
        while [ "${i}" -lt "${WAIT_SECS}" ]; do
            if bash "${HEALTH_SH}" --port "${PORT}" --data-dir "${DATA_DIR}" --engine rust >/dev/null 2>&1; then
                printf 'rolled_back=rust port=%s pids=%s\n' "${PORT}" "$(daemon_pids | tr '\n' ',' | sed 's/,$//')"
                exit 0
            fi
            sleep 1
            i=$((i + 1))
        done
        echo "daemon-engine: Rust 啟動後 ${WAIT_SECS} 秒內未通過健康檢查" >&2
        exit 1
        ;;
    rollback-go)
        [ -n "${PREV_BIN}" ] && [ -n "${OLD_HASH}" ] && [ -n "${OLD_CHECKOUT}" ] || {
            echo "daemon-engine: rollback-go 需要 --prev、--old-hash 與 --old-checkout" >&2
            exit 2
        }
        DEST="${AM_GO_BIN:-${REPO}/target/release/agents-managerd-go}"
        DB_FILE="${DAEMON_DB:-${DATA_DIR}/agents-manager.sqlite3}"
        [ -f "${PREV_BIN}" ] && [ -x "${PREV_BIN}" ] && [ ! -L "${PREV_BIN}" ] || {
            echo "daemon-engine: 找不到可執行的舊 Go binary：${PREV_BIN}" >&2
            exit 1
        }
        [ -f "${DEST}" ] && [ ! -L "${DEST}" ] || {
            echo "daemon-engine: 找不到目前的 Go binary：${DEST}" >&2
            exit 1
        }
        [ "${PREV_BIN}" -ef "${DEST}" ] && {
            echo "daemon-engine: --prev 就是目前的 binary，沒有可退回的舊版" >&2
            exit 2
        }
        [ "$(shasum -a 256 "${PREV_BIN}" | cut -c1-16)" = "${OLD_HASH}" ] || {
            echo "daemon-engine: ${PREV_BIN} 的 sha256 不是 ${OLD_HASH}；沒有停任何 daemon、沒有動 binary" >&2
            exit 1
        }
        OLD_FULL="$(git -C "${OLD_CHECKOUT}" rev-parse HEAD 2>/dev/null || true)"
        case "${OLD_FULL}" in
            ''|*[!0-9a-f]*)
                echo "daemon-engine: 讀不到 --old-checkout 的 HEAD（${OLD_CHECKOUT}）；沒有停任何 daemon" >&2
                exit 1 ;;
        esac
        PREV_VERSION="$("${PREV_BIN}" --version 2>/dev/null | head -n 1 || true)"
        [ "$(awk '{print $3}' <<<"${PREV_VERSION}")" = "${OLD_FULL}" ] || {
            echo "daemon-engine: ${PREV_BIN} 的 --version 不是 ${OLD_FULL}；沒有停任何 daemon、沒有動 binary" >&2
            exit 1
        }
        OLD_UV="$("${PYTHON_BIN}" - "${OLD_CHECKOUT}/godaemon/internal/schemaguard/pinned_gen.go" <<'PY' 2>/dev/null || true
import re, sys
m = re.search(r"PinnedVersion\s+int64\s*=\s*(\d+)", open(sys.argv[1]).read())
print(m.group(1) if m else "")
PY
)"
        DB_UV="$("${SQLITE_BIN}" -readonly "${DB_FILE}" "pragma user_version" 2>/dev/null || true)"
        case "${OLD_UV}" in
            ''|*[!0-9]*)
                echo "daemon-engine: 讀不到舊 build 的 schema 版本（pinned_gen.go）；沒有停任何 daemon" >&2
                exit 1 ;;
        esac
        case "${DB_UV}" in
            ''|*[!0-9]*)
                echo "daemon-engine: 讀不到 DB 的 user_version（${DB_FILE}）；沒有停任何 daemon" >&2
                exit 1 ;;
        esac
        if [ "${DB_UV}" -gt "${OLD_UV}" ]; then
            echo "daemon-engine: DB schema ${DB_UV} 比舊 build 支援的 ${OLD_UV} 還新，拒絕退回；沒有停任何 daemon" >&2
            exit 1
        fi
        if rollback_lock_held "${SUP_DIR}"; then
            echo "daemon-engine: 換版或部署的鎖檔還在（${SUP_DIR}），拒絕退回；--force 也不會略過這一條。確認沒有 swap／部署在跑後再重試；沒有停任何 daemon" >&2
            exit 1
        fi
        if rollback_health_ok; then
            LEASE_MSG="$(rollback_lease_check "${FORCE}")" || {
                echo "daemon-engine: ${LEASE_MSG}；沒有停任何 daemon、沒有動 binary" >&2
                exit 1
            }
            echo "daemon-engine: lease 閘門：${LEASE_MSG}" >&2
        else
            echo "daemon-engine: daemon 沒有回應健康檢查，略過 lease 閘門（換版／部署鎖檔的檢查照常）" >&2
        fi
        RESTORE="${DEST}.restore.$$"
        if ! cp -p "${PREV_BIN}" "${RESTORE}" || [ "$(shasum -a 256 "${RESTORE}" | cut -c1-16)" != "${OLD_HASH}" ]; then
            rm -f "${RESTORE}"
            echo "daemon-engine: 複製舊 binary 失敗或 hash 不符；沒有停任何 daemon、沒有動 binary" >&2
            exit 1
        fi
        PIDS="$(daemon_pids)"
        for p in ${PIDS}; do
            verify_pid "${p}" || {
                rm -f "${RESTORE}"
                echo "daemon-engine: 守門拒絕 pid ${p}；沒有停任何 daemon、沒有動 binary" >&2
                exit 1
            }
        done
        for p in ${PIDS}; do
            stop_pid "${p}" || {
                rm -f "${RESTORE}"
                echo "daemon-engine: 無法停止既有 daemon pid ${p}；binary 沒有動" >&2
                exit 1
            }
        done
        restart_go_build() {
            local i=0
            start_engine go "$1"
            while [ "${i}" -lt "${WAIT_SECS}" ]; do
                if bash "${HEALTH_SH}" --port "${PORT}" --data-dir "${DATA_DIR}" --engine go >/dev/null 2>&1; then
                    return 0
                fi
                sleep 1
                i=$((i + 1))
            done
            return 1
        }
        UNDONE="${DEST}.undone-$(date +%Y%m%d-%H%M%S)-$$"
        recover_undone() {
            local why="$1"
            rm -f "${RESTORE}"
            if [ -e "${UNDONE}" ]; then
                rm -f "${DEST}"
                mv -f "${UNDONE}" "${DEST}" || {
                    echo "daemon-engine: ${why}；無法把 ${UNDONE} 放回 ${DEST}，要人工處理" >&2
                    exit 1
                }
            fi
            if restart_go_build "${DEST}"; then
                echo "daemon-engine: ${why}；已把目前的 binary 放回並重啟" >&2
            else
                echo "daemon-engine: ${why}；已把目前的 binary 放回（${DEST}），但重啟失敗，要人工處理。啟動指令：" >&2
                start_command_text go "${DEST}" >&2
            fi
            exit 1
        }
        mv -f "${DEST}" "${UNDONE}" || recover_undone "第一次改名失敗"
        mv -f "${RESTORE}" "${DEST}" || recover_undone "第二次改名失敗"
        write_selector go || recover_undone "寫選擇檔失敗"
        if restart_go_build "${DEST}"; then
            printf 'rolled_back=go port=%s pids=%s undone=%s\n' "${PORT}" "$(daemon_pids | tr '\n' ',' | sed 's/,$//')" "${UNDONE}"
            exit 0
        fi
        NEW_FULL="$("${UNDONE}" --version 2>/dev/null | head -n 1 | awk '{print $3}' || true)"
        echo "daemon-engine: 舊 Go（${OLD_FULL}）啟動後未通過健康檢查；保留現況，不再自動退回。" >&2
        echo "要改回新版（${NEW_FULL:-未知}），請在確認後執行（走 daemon-swap.sh 的完整守門）：" >&2
        printf '  SWAP_NEWBIN=%q AM_GO_BIN=%q AGM_REPO=%q AM_DATA=%q AM_PORT_SWAP=%q AM_GO_LIVE_ARGS=%q \\\n    bash %q --engine go --sha %q --old %q --old-hash %q --owner <owner> --approval <approval> --checkout <新版 checkout>\n' \
            "${UNDONE}" "${DEST}" "${REPO}" "${DATA_DIR}" "${PORT}" "${AM_GO_LIVE_ARGS:-}" "${SELF_DIR}/daemon-swap.sh" "${NEW_FULL}" "${OLD_FULL}" "${OLD_HASH}" >&2
        exit 1
        ;;
    *)
        usage
        exit 2
        ;;
esac
