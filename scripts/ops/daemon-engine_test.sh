#!/bin/bash
set -euo pipefail
REAL_HERE="$(cd "$(dirname "$0")" && pwd)"
. "${REAL_HERE}/ops-test-guard.sh"
ops_test_guard
HERE="$(mktemp -d "${TMPDIR:-/tmp}/daemon-engine-scripts.XXXXXX")"
trap '/bin/rm -rf "${HERE}"' EXIT
cp "${REAL_HERE}/daemon-engine.sh" "${HERE}/daemon-engine.sh"
ln -s "${REAL_HERE}/daemon-start.py" "${HERE}/daemon-start.py"
ln -s "${REAL_HERE}/daemon-health.sh" "${HERE}/daemon-health.sh"
printf 'dg_verify() { return 0; }\n' > "${HERE}/daemon-guard.sh"
SCRIPT="${HERE}/daemon-engine.sh"
PASS=0
FAIL=0
. "${REAL_HERE}/../test-assertions.sh"

TMP="$(mktemp -d "${TMPDIR:-/tmp}/daemon-engine-test.XXXXXX")"
trap '/bin/rm -rf "${TMP}" "${HERE}"' EXIT

mkdir -p "${TMP}/repo/target/release" "${TMP}/data" "${TMP}/bin"

cat > "${TMP}/bin/pgrep" <<'STUB'
#!/bin/bash
if [ -e "${TMP_STOPPED}" ]; then
    if [ -e "${TMP_STARTED}" ]; then printf '456\n'; fi
    exit 0
fi
printf '123\n'
STUB

cat > "${TMP}/bin/systemd-run" <<'STUB'
#!/bin/bash
echo "$*" >> "${TMP_SR_LOG}"
: > "${TMP_STARTED}"
exit 0
STUB

cat > "${TMP}/bin/curl" <<'STUB'
#!/bin/bash
url=""
for a in "$@"; do url="$a"; done
[ -e "${TMP_STARTED}" ] || exit 7
case "${url}" in
    */api/session) printf '{"token":"t","port":7788}\n200' ;;
    */api/healthz) printf '{"ok":true}\n200' ;;
esac
STUB

cat > "${TMP}/bin/sqlite3" <<'STUB'
#!/bin/bash
printf '%s\n' "${STUB_DB_UV:-10}"
STUB

chmod +x "${TMP}/bin"/*
export TMP_STOPPED="${TMP}/stopped" TMP_STARTED="${TMP}/started" TMP_SR_LOG="${TMP}/sr.log"
cat > "${TMP}/bin/kill" <<'STUB'
#!/bin/bash
if [ "$1" = "-TERM" ] || [ "$1" = "-KILL" ]; then : > "${TMP_STOPPED}"; exit 0; fi
if [ "$1" = "-0" ]; then [ -e "${TMP_STOPPED}" ] && exit 1 || exit 0; fi
exit 0
STUB
chmod +x "${TMP}/bin/kill"

rc=0
PATH="${TMP}/bin:${AM_CANARY_DIR:+$AM_CANARY_DIR:}$PATH" PGREP_BIN="${TMP}/bin/pgrep" CURL_BIN="${TMP}/bin/curl" \
    bash "${SCRIPT}" status --repo "${TMP}/repo" --data-dir "${TMP}/data" >"${TMP}/out" || rc=$?
equals "預設 status 顯示 configured=go" "0" "${rc}"
check "status 包含 configured=go" "configured=go" "${TMP}/out"

bash "${SCRIPT}" use go --data-dir "${TMP}/data" >/dev/null
equals "use go 寫入 daemon.engine" "go" "$(tr -d '[:space:]' < "${TMP}/data/daemon.engine")"

rc=0
bash "${SCRIPT}" use rust --data-dir "${TMP}/data" >/dev/null 2>"${TMP}/err" || rc=$?
equals "use rust 被拒絕" "2" "${rc}"
equals "被拒絕後仍維持 go" "go" "$(tr -d '[:space:]' < "${TMP}/data/daemon.engine")"

echo "${PASS} passed, ${FAIL} failed"
[ "${FAIL}" -eq 0 ]
