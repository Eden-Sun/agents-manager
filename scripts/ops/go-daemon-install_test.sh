#!/bin/bash
set -euo pipefail
HERE="$(cd "$(dirname "$0")" && pwd)"
. "$HERE/ops-test-guard.sh"
ops_test_guard
SCRIPT="${HERE}/go-daemon-install.sh"
PASS=0
FAIL=0
. "${HERE}/../test-assertions.sh"

TMP="$(mktemp -d "${TMPDIR:-/tmp}/go-daemon-install-test.XXXXXX")"
trap '/bin/rm -rf "${TMP}"' EXIT

SHA="0123456789abcdef0123456789abcdef01234567"
make_bin() {
    local p="$1" ver="$2"
    cat > "${p}" <<EOF_BIN
#!/bin/sh
printf '%s\n' '${ver}'
EOF_BIN
    chmod 755 "${p}"
}

DEST="${TMP}/repo/target/release/agents-managerd-go"

make_bin "${TMP}/unknown" "agents-managerd-go go1.27.4 unknown"
rc=0
bash "${SCRIPT}" --bin "${TMP}/unknown" --dest "${DEST}" >/dev/null 2>"${TMP}/err" || rc=$?
equals "拒絕 unknown SHA" "1" "${rc}"
equals "拒絕時不建目的檔" "no" "$([ -e "${DEST}" ] && echo yes || echo no)"

make_bin "${TMP}/dirty" "agents-managerd-go go1.27.4 ${SHA}-dirty"
rc=0
bash "${SCRIPT}" --bin "${TMP}/dirty" --dest "${DEST}" >/dev/null 2>"${TMP}/err" || rc=$?
equals "預設拒絕 -dirty" "1" "${rc}"

rc=0
bash "${SCRIPT}" --bin "${TMP}/dirty" --dest "${DEST}" --allow-dirty >/dev/null 2>"${TMP}/err" || rc=$?
equals "--allow-dirty 可安裝" "0" "${rc}"

make_bin "${TMP}/clean" "agents-managerd-go go1.27.4 ${SHA}"
rc=0
OUT="$(bash "${SCRIPT}" --bin "${TMP}/clean" --dest "${DEST}" 2>"${TMP}/err")" || rc=$?
equals "乾淨 binary 安裝成功" "0" "${rc}"
equals "輸出目的路徑" "${DEST}" "${OUT}"
equals "安裝後 --version 正確" "agents-managerd-go go1.27.4 ${SHA}" "$("${DEST}" --version)"

ln -sf "${TMP}/clean" "${TMP}/sym"
rc=0
bash "${SCRIPT}" --bin "${TMP}/clean" --dest "${TMP}/sym" >/dev/null 2>"${TMP}/err" || rc=$?
equals "拒絕覆蓋 symlink" "1" "${rc}"

echo "${PASS} passed, ${FAIL} failed"
[ "${FAIL}" -eq 0 ]
