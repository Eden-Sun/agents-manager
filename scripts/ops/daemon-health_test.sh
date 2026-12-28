#!/bin/bash
set -euo pipefail
HERE="$(cd "$(dirname "$0")" && pwd)"
. "$HERE/ops-test-guard.sh"
ops_test_guard
SCRIPT="${HERE}/daemon-health.sh"
PASS=0
FAIL=0
. "${HERE}/../test-assertions.sh"

TMP="$(mktemp -d "${TMPDIR:-/tmp}/daemon-health-test.XXXXXX")"
trap '/bin/rm -rf "${TMP}"' EXIT

mkdir -p "${TMP}/bin" "${TMP}/data"
cat > "${TMP}/bin/curl" <<'STUB'
#!/bin/bash
url=""
for a in "$@"; do
    url="$a"
done
case "$url" in
    */api/supervisor*)
        [[ "$*" != *tok-1* && "$*" == *"-H @-"* ]] || exit 1
        [[ "$(cat)" == "X-AM-Token: tok-1" ]] || exit 1 ;;
esac
case "${url}" in
    */api/session)
        printf '{"token":"tok-1","port":7788}\n200' ;;
    */api/healthz)
        printf '%s\n%s' "${STUB_HEALTHZ_BODY:-{\"ok\":true}}" "${STUB_HEALTHZ_CODE:-200}" ;;
    */api/supervisor/health)
        printf '%s' "${STUB_SUP_HEALTH_CODE:-200}" ;;
    */api/supervisor)
        printf '{"last_deploy":{"sha_full":"%s","dirty":%s}}\n200' "${STUB_SHA:-abc}" "${STUB_DIRTY:-false}" ;;
esac
STUB
chmod +x "${TMP}/bin/curl"

rc=0
CURL_BIN="${TMP}/bin/curl" bash "${SCRIPT}" --port 7788 --data-dir "${TMP}/data" --engine rust >/dev/null 2>"${TMP}/err" || rc=$?
equals "預設未設 selector 符合 go 且健康" "0" "${rc}"

printf 'rust\n' > "${TMP}/data/daemon.engine"
rc=0
CURL_BIN="${TMP}/bin/curl" bash "${SCRIPT}" --port 7788 --data-dir "${TMP}/data" --engine rust >/dev/null 2>"${TMP}/err" || rc=$?
equals "舊 selector=rust 視為 go 且健康" "0" "${rc}"

printf 'bogus\n' > "${TMP}/data/daemon.engine"
rc=0
CURL_BIN="${TMP}/bin/curl" bash "${SCRIPT}" --port 7788 --data-dir "${TMP}/data" --engine go >/dev/null 2>"${TMP}/err" || rc=$?
equals "selector 內容無效時應失敗" "1" "${rc}"

printf 'go\n' > "${TMP}/data/daemon.engine"
rc=0
CURL_BIN="${TMP}/bin/curl" STUB_SHA="1111111111111111111111111111111111111111" STUB_DIRTY=false \
    bash "${SCRIPT}" --port 7788 --data-dir "${TMP}/data" --engine go --require-sha "1111111111111111111111111111111111111111" --require-clean >/dev/null 2>"${TMP}/err" || rc=$?
equals "go 健康檢查含 SHA 與 clean 通過" "0" "${rc}"

rc=0
CURL_BIN="${TMP}/bin/curl" STUB_SHA="1111111111111111111111111111111111111111" STUB_DIRTY=true \
    bash "${SCRIPT}" --port 7788 --data-dir "${TMP}/data" --engine go --require-clean >/dev/null 2>"${TMP}/err" || rc=$?
equals "dirty 時 --require-clean 失敗" "1" "${rc}"

rc=0
CURL_BIN="${TMP}/bin/curl" STUB_HEALTHZ_CODE=503 STUB_HEALTHZ_BODY='{"ok":false}' \
    bash "${SCRIPT}" --port 7788 --data-dir "${TMP}/data" >/dev/null 2>"${TMP}/err" || rc=$?
equals "/api/healthz 503 時失敗" "1" "${rc}"

sh -n "$HERE/../remote-loop-test.sh"
for script in "$HERE/go-front/post-swap-check.sh" "$HERE/../remote-loop-test.sh" "$HERE/../hook-timing-test.sh" "$HERE/../hook-smoke.sh"; do
    rc=0
    grep -q -- "-H @-" "$script" || rc=1
    if grep -Eq -- '-H "X-AM-.*Token:|--token"?(,| )' "$script"; then rc=1; fi
    equals "stdin headers in ${script##*/}" 0 "$rc"
done

echo "${PASS} passed, ${FAIL} failed"
[ "${FAIL}" -eq 0 ]
