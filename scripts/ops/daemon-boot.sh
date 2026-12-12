#!/bin/bash
set -u

AGM_REPO="${AGM_REPO:-$HOME/project/agents-manager}"
AM_DATA="${AM_DATA_DIR:-$HOME/.config/agents-manager}"
DLOG="${DAEMON_LOG:-$AM_DATA/daemon.log}"
PORT="${AM_PORT_CHECK:-7788}"
SELF_DIR="$(cd "$(dirname "$0")" && pwd)" || exit 1
START_PY="${AGM_START_PY:-$SELF_DIR/daemon-start.py}"
GO_LIVE_ARGS="${AM_GO_LIVE_ARGS:---live --port ${PORT} --data-dir ${AM_DATA}}"
WAIT_SECS="${DAEMON_BOOT_WAIT_SECS:-60}"
SYSTEMD_RUN="${SYSTEMD_RUN_BIN:-systemd-run}"
CURL="${CURL_BIN:-curl}"
AGM="${AGM_BIN:-$HOME/.config/agents-manager/supervisor/AGM/bin/agm}"
LOG="${DAEMON_BOOT_LOG:-$HOME/.config/agents-manager/supervisor/AGM/daemon-boot.log}"
mkdir -p "$(dirname "$LOG")" 2>/dev/null

log() { echo "$(date '+%F %T') $*" >> "$LOG"; }

OWNER=daemon-boot
. "$(dirname "$0")/kick-common.sh" 2>/dev/null || {
  _m="找不到 $(dirname "$0")/kick-common.sh，daemon-boot.sh 停擺（它要和 kick 一起裝進 bin/）"
  log "ALERT kick_common_missing：${_m}"
  [ -x "$AGM" ] && "$AGM" --compact ops-alert --source daemon-boot --reason kick_common_missing --detail "$_m" >> "$LOG" 2>&1
  exit 1
}

alive() {
  local code
  code=$("$CURL" -sS -o /dev/null -m 3 -w '%{http_code}' "http://127.0.0.1:${PORT}/api/session" 2>/dev/null) || return 1
  case "$code" in 2??|401) return 0 ;; *) return 1 ;; esac
}

if alive; then
  log "daemon 已在 127.0.0.1:${PORT} 跑，不用起"
  exit 0
fi

resolve_engine() {
  local raw="" selector="${AM_DATA}/daemon.engine"
  if [ -n "${AM_DAEMON_ENGINE:-}" ]; then
    raw="${AM_DAEMON_ENGINE}"
  elif [ -L "${selector}" ]; then
    alert invalid_daemon_engine "${selector} 是 symlink，拒絕啟動"
    return 1
  elif [ -e "${selector}" ]; then
    if [ ! -f "${selector}" ]; then
      alert invalid_daemon_engine "${selector} 不是一般檔案，拒絕啟動"
      return 1
    fi
    raw="$(tr -d '[:space:]' < "${selector}" 2>/dev/null || true)"
  fi
  [ -n "${raw}" ] || raw="rust"
  case "${raw}" in
    rust | go) printf '%s\n' "${raw}" ;;
    *)
      alert invalid_daemon_engine "daemon.engine=${raw} 無效（只能是 rust 或 go）"
      return 1
      ;;
  esac
}

ENGINE="$(resolve_engine)" || exit 1

if [ "${ENGINE}" = "go" ]; then
  BIN_PATH="${AM_GO_BIN:-${AGM_REPO}/target/release/agents-managerd-go}"
  if [ ! -x "${BIN_PATH}" ]; then
    alert binary_missing "找不到 ${BIN_PATH}；開機後 Go daemon 起不來。先建置並安裝 agents-managerd-go"
    exit 1
  fi
else
  BIN_PATH="${AM_RUST_BIN:-${AGM_REPO}/target/release/agents-managerd}"
  if [ ! -x "${BIN_PATH}" ]; then
    alert binary_missing "找不到 ${BIN_PATH}；開機後 daemon 起不來。在 ${AGM_REPO} 跑 cargo build --release -p agents-managerd"
    exit 1
  fi
fi

if [ ! -r "$START_PY" ]; then
  FALLBACK="$AGM_REPO/scripts/ops/daemon-start.py"
  if [ -r "$FALLBACK" ]; then
    START_PY="$FALLBACK"
  else
    alert start_script_missing "找不到 daemon-start.py（${START_PY}、${FALLBACK}）；開機後 daemon 起不來"
    exit 1
  fi
fi

[ -n "${XDG_RUNTIME_DIR:-}" ] || export XDG_RUNTIME_DIR="/run/user/$(id -u)"
PYTHON="$(command -v python3 || echo python3)"
log "daemon 沒在跑（engine=${ENGINE}），用 systemd-run 起 ${BIN_PATH}（log ${DLOG}）"
if [ "${ENGINE}" = "go" ]; then
  START_ARGS=(--engine go --data-dir "${AM_DATA}")
  [ -n "${AM_GO_BIN:-}" ] && START_ARGS+=(--bin "${AM_GO_BIN}")
  START_ARGS+=(--live-args "${GO_LIVE_ARGS}")
  "$SYSTEMD_RUN" --user --collect --unit="am-daemon-boot-$(date +%s)" -p Type=forking -p KillMode=process \
    -- "$PYTHON" "$START_PY" "${START_ARGS[@]}" "$AGM_REPO" "$DLOG" >> "$LOG" 2>&1 || log "WARN: systemd-run rc=${?}（下面的 /api/session 驗證會接手判斷）"
else
  "$SYSTEMD_RUN" --user --collect --unit="am-daemon-boot-$(date +%s)" -p Type=forking -p KillMode=process \
    -- "$PYTHON" "$START_PY" "$AGM_REPO" "$DLOG" >> "$LOG" 2>&1 || log "WARN: systemd-run rc=${?}（下面的 /api/session 驗證會接手判斷）"
fi

waited=0
while [ "$waited" -lt "$WAIT_SECS" ]; do
  if alive; then
    log "daemon 已起來（等了 ${waited} 秒）"
    exit 0
  fi
  sleep 1
  waited=$((waited + 1))
done
alert boot_start_failed "開機起 daemon 後 ${WAIT_SECS} 秒內 127.0.0.1:${PORT}/api/session 都沒回應；看 ${DLOG} 與 ${LOG}"
exit 1
