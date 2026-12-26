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
{ cat "${REAL_HERE}/daemon-guard.sh"; printf '\ndg_verify() { return 0; }\n'; } > "${HERE}/daemon-guard.sh"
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
if [ -n "${STUB_CMDLINES:-}" ]; then
    printf '%s\n' "${STUB_CMDLINES}" | while read -r pid cmd; do
        if printf '%s\n' "${cmd}" | grep -Eq -- "$2"; then echo "${pid}"; fi
    done
    exit 0
fi
printf '123\n'
STUB

cat > "${TMP}/bin/ps" <<'STUB'
#!/bin/bash
printf '%s\n' "${STUB_PS_ROWS:-}"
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
export TMP_STOPPED="${TMP}/stopped" TMP_STARTED="${TMP}/started" TMP_SR_LOG="${TMP}/sr.log" TMP_KILLS="${TMP}/kills.log"
cat > "${TMP}/bin/kill" <<'STUB'
#!/bin/bash
echo "$*" >> "${TMP_KILLS}"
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

mkdir -p "${TMP}/old/godaemon/internal/schemaguard" "${TMP}/agm"
printf 'const PinnedVersion int64 = 10\n' > "${TMP}/old/godaemon/internal/schemaguard/pinned_gen.go"
git -C "${TMP}/old" init -q
git -C "${TMP}/old" -c user.name=t -c user.email=t@example.invalid commit -q --allow-empty -m old
OLD_SHA="$(git -C "${TMP}/old" rev-parse HEAD)"
PREV="${TMP}/prev-go"
printf '#!/bin/sh\necho agents-managerd-go go1 %s\n' "${OLD_SHA}" > "${PREV}"
chmod +x "${PREV}"
DEST="${TMP}/repo/target/release/agents-managerd-go"

rollback_go() {
    rm -f "${TMP_STOPPED:?}" "${TMP_STARTED:?}"
    : > "${TMP_KILLS}"
    printf 'current-go\n' > "${DEST}"
    rc=0
    PATH="${TMP}/bin:${AM_CANARY_DIR:+$AM_CANARY_DIR:}$PATH" PGREP_BIN="${TMP}/bin/pgrep" PS_BIN="${TMP}/bin/ps" \
        CURL_BIN="${TMP}/bin/curl" KILL_BIN="${TMP}/bin/kill" SQLITE_BIN="${TMP}/bin/sqlite3" \
        SYSTEMD_RUN_BIN="${TMP}/bin/systemd-run" AGM_OPS_PLATFORM=linux AGM_DIR="${TMP}/agm" \
        STUB_CMDLINES="$1" STUB_PS_ROWS="$2" \
        bash "${SCRIPT}" rollback-go --prev "${PREV}" --old-hash "$(shasum -a 256 "${PREV}" | cut -c1-16)" \
        --old-checkout "${TMP}/old" --repo "${TMP}/repo" --data-dir "${TMP}/data" --port 45680 --wait 3 \
        >"${TMP}/out" 2>"${TMP}/err" || rc=$?
}

for custom in "" "${DEST}"; do
[ -z "${custom}" ] || export AM_GO_BIN="${custom}"
rollback_go "121 ${DEST} hook claude --bot b --port 7788 --data-dir /d
122 ${DEST} statusline --bot b --port 7788 --data-dir /d
123 ./target/release/agents-managerd-go --live" ""
equals "hook／statusline 在跑（AM_GO_BIN=${AM_GO_BIN:-未設}）：rollback-go 照常退回" "${rc}" "0"
equals "hook／statusline 在跑（AM_GO_BIN=${AM_GO_BIN:-未設}）：只停 daemon" "$(grep -e '^-TERM' "${TMP_KILLS}" || true)" "-TERM 123"
equals "hook／statusline 在跑（AM_GO_BIN=${AM_GO_BIN:-未設}）：binary 已換回舊版" "$(cat "${DEST}")" "$(cat "${PREV}")"
done
unset AM_GO_BIN

rollback_go "122 ./target/release/agents-managerd-go --live
123 ./target/release/agents-managerd-go --live" "123 1 Sat Dec 26 14:46:20 2026 agents-managerd
122 123 Sat Dec 26 14:46:25 2026 agents-managerd"
equals "daemon 的子行程：rollback-go 照常退回" "${rc}" "0"
equals "daemon 的子行程：只停父行程" "$(grep -e '^-TERM' "${TMP_KILLS}" || true)" "-TERM 123"

rollback_go "122 ${DEST} serve
123 ./target/release/agents-managerd-go --live" "123 1 Sat Dec 26 14:46:20 2026 agents-managerd
122 1 Sat Dec 26 14:46:25 2026 agents-managerd"
equals "兩顆不相干的 daemon：rollback-go 拒絕" "${rc}" "1"
check "兩顆不相干的 daemon：講明原因" "找到 2 顆 daemon" "${TMP}/err"
check "兩顆不相干的 daemon：列出每一顆" "matching daemon process: pid=122 ppid=1 start=Sat Dec 26 14:46:25 2026 program=agents-managerd" "${TMP}/err"
equals "兩顆不相干的 daemon：沒有送任何訊號" "$(wc -c < "${TMP_KILLS}" | tr -d ' ')" "0"
equals "兩顆不相干的 daemon：binary 沒動" "$(cat "${DEST}")" "current-go"
equals "兩顆不相干的 daemon：沒有留下暫存檔" "$(find "${TMP}/repo/target/release" -name '*.restore.*' | wc -l | tr -d ' ')" "0"

echo "${PASS} passed, ${FAIL} failed"
[ "${FAIL}" -eq 0 ]
