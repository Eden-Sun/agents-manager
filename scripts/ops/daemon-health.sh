#!/bin/bash
set -euo pipefail

PORT="${AM_PORT_CHECK:-7788}"
DATA_DIR="${AM_DATA_DIR:-${AM_DATA:-$HOME/.config/agents-manager}}"
ENGINE=""
REQUIRE_SHA=""
REQUIRE_CLEAN=0
CHECK_SUPERVISOR=0
TIMEOUT="${DAEMON_HEALTH_TIMEOUT:-5}"
CURL_BIN="${CURL_BIN:-curl}"
PYTHON_BIN="${PYTHON_BIN:-python3}"

usage() {
    cat >&2 <<'EOF'
usage: daemon-health.sh [--port <port>] [--data-dir <dir>] [--engine go] [--require-sha <sha>] [--require-clean] [--check-supervisor] [--timeout <secs>]
EOF
}

require_value() {
    if [ "$#" -lt 2 ] || [ -z "${2:-}" ]; then
        usage
        exit 2
    fi
}

while [ "$#" -gt 0 ]; do
    case "$1" in
        --port) require_value "$@"; PORT="$2"; shift 2 ;;
        --data-dir) require_value "$@"; DATA_DIR="$2"; shift 2 ;;
        --engine) require_value "$@"; ENGINE="$2"; shift 2 ;;
        --require-sha) require_value "$@"; REQUIRE_SHA="$2"; CHECK_SUPERVISOR=1; shift 2 ;;
        --require-clean) REQUIRE_CLEAN=1; CHECK_SUPERVISOR=1; shift ;;
        --check-supervisor) CHECK_SUPERVISOR=1; shift ;;
        --timeout) require_value "$@"; TIMEOUT="$2"; shift 2 ;;
        -h | --help) usage; exit 0 ;;
        *) echo "daemon-health: unknown argument: $1" >&2; usage; exit 2 ;;
    esac
done

if [ -n "${ENGINE}" ]; then
    case "${ENGINE}" in
        rust | go) ENGINE="go" ;;
        *) echo "daemon-health: 無效的 --engine '${ENGINE}'" >&2; exit 2 ;;
    esac
    SELECTOR="${DATA_DIR}/daemon.engine"
    if [ -L "${SELECTOR}" ]; then
        echo "daemon-health: ${SELECTOR} 不可為 symlink" >&2
        exit 1
    fi
    CONFIGURED="go"
    if [ -f "${SELECTOR}" ]; then
        RAW="$(tr -d '[:space:]' < "${SELECTOR}")"
        if [ -n "${RAW}" ]; then
            CONFIGURED="${RAW}"
            [ "${CONFIGURED}" = "rust" ] && CONFIGURED="go"
        fi
    fi
    if [ "${CONFIGURED}" != "${ENGINE}" ]; then
        echo "daemon-health: daemon.engine=${CONFIGURED}，不符合預期的 ${ENGINE}" >&2
        exit 1
    fi
fi

BASE="http://127.0.0.1:${PORT}"
SESSION_JSON="$("${CURL_BIN}" -sS -m "${TIMEOUT}" -w '\n%{http_code}' "${BASE}/api/session" 2>/dev/null || true)"
SESSION_CODE="$(printf '%s\n' "${SESSION_JSON}" | tail -n 1)"
SESSION_BODY="$(printf '%s\n' "${SESSION_JSON}" | sed '$d')"
case "${SESSION_CODE}" in
    200) ;;
    401)
        if [ "${CHECK_SUPERVISOR}" = 1 ]; then
            echo "daemon-health: /api/session 回 401，無法做 supervisor 檢查" >&2
            exit 1
        fi
        ;;
    *)
        echo "daemon-health: ${BASE}/api/session 回應異常（HTTP ${SESSION_CODE:-err}）" >&2
        exit 1
        ;;
esac

HEALTHZ_OUT="$("${CURL_BIN}" -sS -m "${TIMEOUT}" -w '\n%{http_code}' "${BASE}/api/healthz" 2>/dev/null || true)"
HEALTHZ_CODE="$(printf '%s\n' "${HEALTHZ_OUT}" | tail -n 1)"
HEALTHZ_BODY="$(printf '%s\n' "${HEALTHZ_OUT}" | sed '$d')"
[ "${HEALTHZ_CODE}" = "200" ] || {
    echo "daemon-health: ${BASE}/api/healthz 回 HTTP ${HEALTHZ_CODE:-err}" >&2
    exit 1
}
HEALTHZ_OK="$("${PYTHON_BIN}" - "${HEALTHZ_BODY}" <<'PY'
import json, sys
try:
    d = json.loads(sys.argv[1])
except Exception:
    print("bad_json")
    raise SystemExit
print("ok" if d.get("ok") is True else "not_ok")
PY
)"
[ "${HEALTHZ_OK}" = "ok" ] || {
    echo "daemon-health: /api/healthz 內容非 ok=true：${HEALTHZ_BODY}" >&2
    exit 1
}

if [ "${CHECK_SUPERVISOR}" = 1 ]; then
    TOKEN="$(SESSION_BODY="${SESSION_BODY}" "${PYTHON_BIN}" - <<'PY'
import json, os
try:
    print((json.loads(os.environ["SESSION_BODY"]) or {}).get("token") or "")
except Exception:
    print("")
PY
)"
    [ -n "${TOKEN}" ] || {
        echo "daemon-health: /api/session 缺少 token" >&2
        exit 1
    }
    SUP_HEALTH_CODE="$(printf 'X-AM-Token: %s\n' "$TOKEN" | "${CURL_BIN}" -sS -m "${TIMEOUT}" -o /dev/null -w '%{http_code}' -H @- "${BASE}/api/supervisor/health" 2>/dev/null || true)"
    [ "${SUP_HEALTH_CODE}" = "200" ] || {
        echo "daemon-health: /api/supervisor/health 回 HTTP ${SUP_HEALTH_CODE:-err}" >&2
        exit 1
    }
    if [ -n "${REQUIRE_SHA}" ] || [ "${REQUIRE_CLEAN}" = 1 ]; then
        SUP_OUT="$(printf 'X-AM-Token: %s\n' "$TOKEN" | "${CURL_BIN}" -sS -m "${TIMEOUT}" -w '\n%{http_code}' -H @- "${BASE}/api/supervisor" 2>/dev/null || true)"
        SUP_CODE="$(printf '%s\n' "${SUP_OUT}" | tail -n 1)"
        SUP_BODY="$(printf '%s\n' "${SUP_OUT}" | sed '$d')"
        [ "${SUP_CODE}" = "200" ] || {
            echo "daemon-health: /api/supervisor 回 HTTP ${SUP_CODE:-err}" >&2
            exit 1
        }
        "${PYTHON_BIN}" - "${SUP_BODY}" "${REQUIRE_SHA}" "${REQUIRE_CLEAN}" <<'PY'
import json, sys
body, want_sha, req_clean = sys.argv[1], sys.argv[2], sys.argv[3] == "1"
d = json.loads(body)
ld = d.get("last_deploy") or {}
sha = ld.get("sha_full") or ""
dirty = ld.get("dirty")
if want_sha and sha != want_sha:
    raise SystemExit(f"last_deploy.sha_full={sha!r} != {want_sha!r}")
if req_clean and dirty is not False:
    raise SystemExit(f"last_deploy.dirty={dirty!r} != False")
PY
    fi
fi

printf 'ok port=%s\n' "${PORT}"
