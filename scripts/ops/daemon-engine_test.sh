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

mkdir -p "${TMP}/repo/target/release" "${TMP}/repo/crates/am-base/src" "${TMP}/data" "${TMP}/bin"
printf 'pub const SCHEMA_HISTORY: &[(i64, &str)] = &[\n    (9, "bbb"),\n    (10, "aaa"),\n];\n' > "${TMP}/repo/crates/am-base/src/db.rs"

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
equals "預設 status 顯示 configured=rust" "0" "${rc}"
check "status 包含 configured=rust" "configured=rust" "${TMP}/out"

bash "${SCRIPT}" use go --data-dir "${TMP}/data" >/dev/null
equals "use go 寫入 daemon.engine" "go" "$(tr -d '[:space:]' < "${TMP}/data/daemon.engine")"

rc=0
bash "${SCRIPT}" rollback-rust --repo "${TMP}/repo" --data-dir "${TMP}/data" >/dev/null 2>"${TMP}/err" || rc=$?
equals "缺少 Rust binary 時拒絕退回（不覆寫 selector）" "1" "${rc}"
equals "失敗時仍維持 go" "go" "$(tr -d '[:space:]' < "${TMP}/data/daemon.engine")"

printf '#!/bin/sh\nexit 0\n' > "${TMP}/repo/target/release/agents-managerd"
chmod 755 "${TMP}/repo/target/release/agents-managerd"
printf 'db' > "${TMP}/data/agents-manager.sqlite3"
rc=0
STUB_DB_UV=99 SQLITE_BIN="${TMP}/bin/sqlite3" bash "${SCRIPT}" rollback-rust --repo "${TMP}/repo" --data-dir "${TMP}/data" >/dev/null 2>"${TMP}/err" || rc=$?
equals "DB schema 新於 Rust 時拒絕退回" "1" "${rc}"

rc=0
PATH="${TMP}/bin:${AM_CANARY_DIR:+$AM_CANARY_DIR:}$PATH" AGM_OPS_PLATFORM=linux \
    PGREP_BIN="${TMP}/bin/pgrep" KILL_BIN="${TMP}/bin/kill" CURL_BIN="${TMP}/bin/curl" SQLITE_BIN="${TMP}/bin/sqlite3" \
    SYSTEMD_RUN_BIN="${TMP}/bin/systemd-run" STUB_DB_UV=10 \
    bash "${SCRIPT}" rollback-rust --repo "${TMP}/repo" --data-dir "${TMP}/data" --wait 3 >"${TMP}/out" 2>"${TMP}/err" || rc=$?
equals "一鍵退回 Rust 成功" "0" "${rc}"
equals "daemon.engine 已切回 rust" "rust" "$(tr -d '[:space:]' < "${TMP}/data/daemon.engine")"
check "啟動參數帶 --engine rust" "--engine rust --data-dir ${TMP}/data" "${TMP_SR_LOG}"

echo "${PASS} passed, ${FAIL} failed"
[ "${FAIL}" -eq 0 ]
