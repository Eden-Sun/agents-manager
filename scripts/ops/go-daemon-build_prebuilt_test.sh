#!/bin/bash
set -euo pipefail
HERE="$(cd "$(dirname "$0")" && pwd)"
. "$HERE/ops-test-guard.sh"
ops_test_guard
SCRIPT="$HERE/go-daemon-build.sh"
PASS=0
FAIL=0
. "$HERE/../test-assertions.sh"

TMP="$(mktemp -d "${TMPDIR:-/tmp}/go-daemon-build-prebuilt-test.XXXXXX")"
trap '/bin/rm -rf "${TMP}"' EXIT

mkdir -p "${TMP}/bin"
cat > "${TMP}/bin/go" <<'STUB'
#!/bin/bash
set -eu
echo call >> "${FAKE_GO_LOG}"
out=""
ldflags=""
while [ "$#" -gt 0 ]; do
    case "$1" in
        -o) out="$2"; shift 2 ;;
        -ldflags) ldflags="$2"; shift 2 ;;
        *) shift ;;
    esac
done
rev="$(printf '%s' "${ldflags}" | sed -n 's/.*Revision=\([^ ]*\).*/\1/p')"
mod="$(printf '%s' "${ldflags}" | sed -n 's/.*Modified=\([^ ]*\).*/\1/p')"
suffix=""
[ "${mod}" = false ] || suffix="-dirty"
cat > "${out}" <<EOF_BIN
#!/bin/sh
if [ "\${1:-}" = --version ]; then
    printf 'agents-managerd-go go1.27.4 %s%s\n' "${rev}" "${suffix}"
fi
EOF_BIN
chmod +x "${out}"
STUB
cat > "${TMP}/bin/bun" <<'STUB'
#!/bin/bash
set -eu
echo "call $*" >> "${BUN_LOG}"
if [ "${1:-}" = --version ]; then echo "1.2.3"; exit 0; fi
if [ "$1" = run ] && [ -n "${4:-}" ]; then
    mkdir -p "$4"
    printf '<script src="/app.js"></script>\n' > "$4/index.html"
    printf 'console.log("v1");\n' > "$4/app.js"
fi
exit 0
STUB
printf '#!/bin/bash\nexit 0\n' > "${TMP}/bin/node"
chmod +x "${TMP}/bin/go" "${TMP}/bin/bun" "${TMP}/bin/node"

REPO="${TMP}/repo"
mkdir -p "${REPO}/web/src" "${REPO}/godaemon/cmd/agents-managerd-go" "${REPO}/godaemon/internal/webui/dist" "${REPO}/scripts/ops"
cp "${SCRIPT}" "${REPO}/scripts/ops/go-daemon-build.sh"
cp "$HERE/build-web-bundle.py" "${REPO}/scripts/ops/"
chmod +x "${REPO}/scripts/ops/go-daemon-build.sh"
printf 'module example.com/test\n' > "${REPO}/godaemon/go.mod"
printf 'package main\n' > "${REPO}/godaemon/cmd/agents-managerd-go/main.go"
printf '<html><script src="/src/main.tsx"></script></html>\n' > "${REPO}/web/index.html"
printf 'console.log("src");\n' > "${REPO}/web/src/main.tsx"
printf '/web/dist\n/target\n/godaemon/internal/webui/dist/*\n!/godaemon/internal/webui/dist/.gitkeep\n' > "${REPO}/.gitignore"
touch "${REPO}/godaemon/internal/webui/dist/.gitkeep"
git -C "${REPO}" init -q
git -C "${REPO}" config user.email t@t.invalid
git -C "${REPO}" config user.name t
git -C "${REPO}" add -A
git -C "${REPO}" commit -qm init

export FAKE_GO_LOG="${TMP}/go.log" BUN_LOG="${TMP}/bun.log"
export GO_BIN="${TMP}/bin/go" BUN_BIN="${TMP}/bin/bun"
export GO_DAEMON_PREBUILT_DIR="${TMP}/prebuilt"
unset GO_DAEMON_PREBUILT_DISABLE GO_DAEMON_FORCE_BUILD GO_DAEMON_FORCE_WEB
: > "${FAKE_GO_LOG}"
: > "${BUN_LOG}"
OUT="${TMP}/out/agents-managerd-go"
SHA="$(git -C "${REPO}" rev-parse HEAD)"

go_calls() { wc -l < "${FAKE_GO_LOG}" | tr -d ' '; }
bun_calls() { wc -l < "${BUN_LOG}" | tr -d ' '; }
cached_count() { ls "${GO_DAEMON_PREBUILT_DIR}"/agents-managerd-go-* 2>/dev/null | grep -v '\.sha256$' | wc -l | tr -d ' '; }

run_build() {
    PATH="${TMP}/bin:${AM_CANARY_DIR:+$AM_CANARY_DIR:}$PATH" \
        bash "${REPO}/scripts/ops/go-daemon-build.sh" --build-web --require-clean --repo "${REPO}" --out "${OUT}"
}

rc=0
run_build >"${TMP}/out1.txt" 2>"${TMP}/err1" || rc=$?
equals "首次乾淨建置成功" "0" "${rc}"
equals "首次建置產物 --version 含 SHA" "agents-managerd-go go1.27.4 ${SHA}" "$("${OUT}" --version)"
CACHED_BIN="$(ls "${GO_DAEMON_PREBUILT_DIR}"/agents-managerd-go-* | grep -v '\.sha256$' | head -n 1)"
equals "首次建置後 cache 有 binary" "yes" "$([ -f "${CACHED_BIN}" ] && echo yes || echo no)"
equals "cache binary 名含 HEAD SHA" "yes" "$(case "${CACHED_BIN}" in *"${SHA}"*) echo yes ;; *) echo no ;; esac)"
if command -v sha256sum >/dev/null 2>&1; then
    equals "sidecar 與 binary sha256 相符" "$(sha256sum "${CACHED_BIN}" | awk '{print $1}')" "$(tr -d '[:space:]' < "${CACHED_BIN}.sha256")"
else
    equals "sidecar 與 binary sha256 相符" "$(shasum -a 256 "${CACHED_BIN}" | awk '{print $1}')" "$(tr -d '[:space:]' < "${CACHED_BIN}.sha256")"
fi

go_before="$(go_calls)"
bun_before="$(bun_calls)"
rc=0
run_build >"${TMP}/out2.txt" 2>"${TMP}/err2" || rc=$?
equals "第二次乾淨建置成功" "0" "${rc}"
check "第二次命中 prebuilt cache" "prebuilt cache hit" "${TMP}/err2"
equals "命中時不呼叫 go" "${go_before}" "$(go_calls)"
equals "命中時不呼叫 bun" "${bun_before}" "$(bun_calls)"
equals "命中產物 --version 含 SHA" "agents-managerd-go go1.27.4 ${SHA}" "$("${OUT}" --version)"

printf 'dirty\n' >> "${REPO}/godaemon/cmd/agents-managerd-go/main.go"
go_before="$(go_calls)"
rc=0
PATH="${TMP}/bin:${AM_CANARY_DIR:+$AM_CANARY_DIR:}$PATH" \
    bash "${REPO}/scripts/ops/go-daemon-build.sh" --build-web --repo "${REPO}" --out "${OUT}" >"${TMP}/out3.txt" 2>"${TMP}/err3" || rc=$?
equals "godaemon 髒時繞過 cache 並建置成功" "0" "${rc}"
check_no "godaemon 髒時不命中 cache" "prebuilt cache hit" "${TMP}/err3"
equals "godaemon 髒時有呼叫 go" "yes" "$([ "$(go_calls)" -gt "${go_before}" ] && echo yes || echo no)"
equals "godaemon 髒時產物帶 -dirty" "agents-managerd-go go1.27.4 ${SHA}-dirty" "$("${OUT}" --version)"
git -C "${REPO}" checkout -q -- godaemon/cmd/agents-managerd-go/main.go

printf 'dirty\n' >> "${REPO}/web/src/main.tsx"
go_before="$(go_calls)"
rc=0
PATH="${TMP}/bin:${AM_CANARY_DIR:+$AM_CANARY_DIR:}$PATH" \
    bash "${REPO}/scripts/ops/go-daemon-build.sh" --build-web --repo "${REPO}" --out "${OUT}" >"${TMP}/out4.txt" 2>"${TMP}/err4" || rc=$?
equals "web 髒時繞過 cache 並建置成功" "0" "${rc}"
check_no "web 髒時不命中 cache" "prebuilt cache hit" "${TMP}/err4"
equals "web 髒時有呼叫 go" "yes" "$([ "$(go_calls)" -gt "${go_before}" ] && echo yes || echo no)"
git -C "${REPO}" checkout -q -- web/src/main.tsx

printf 'corrupted\n' > "${CACHED_BIN}.sha256"
go_before="$(go_calls)"
rc=0
run_build >"${TMP}/out5.txt" 2>"${TMP}/err5" || rc=$?
equals "sidecar 損壞時重建成功" "0" "${rc}"
check_no "sidecar 損壞時不命中 cache" "prebuilt cache hit" "${TMP}/err5"
equals "sidecar 損壞時有呼叫 go" "yes" "$([ "$(go_calls)" -gt "${go_before}" ] && echo yes || echo no)"
if command -v sha256sum >/dev/null 2>&1; then
    equals "重建後 sidecar 被修回" "$(sha256sum "${CACHED_BIN}" | awk '{print $1}')" "$(tr -d '[:space:]' < "${CACHED_BIN}.sha256")"
fi

for i in 1 2 3 4 5 6; do
    fake="${GO_DAEMON_PREBUILT_DIR}/agents-managerd-go-000000000000000000000000000000000000000${i}-planted"
    printf 'fake-%s\n' "${i}" > "${fake}"
    printf 'deadbeef\n' > "${fake}.sha256"
    touch -t "20200101000${i}" "${fake}" "${fake}.sha256"
done
printf '// change\n' >> "${REPO}/godaemon/cmd/agents-managerd-go/main.go"
git -C "${REPO}" commit -qam change-godaemon
SHA2="$(git -C "${REPO}" rev-parse HEAD)"
rc=0
run_build >"${TMP}/out6.txt" 2>"${TMP}/err6" || rc=$?
equals "新 SHA 建置成功" "0" "${rc}"
equals "prune 後只留最新 5 顆 binary" "5" "$(cached_count)"
equals "最新 SHA 的 binary 還在" "yes" "$(ls "${GO_DAEMON_PREBUILT_DIR}"/agents-managerd-go-"${SHA2}"-* >/dev/null 2>&1 && echo yes || echo no)"
equals "最舊的 planted binary 被 prune" "no" "$([ -e "${GO_DAEMON_PREBUILT_DIR}/agents-managerd-go-0000000000000000000000000000000000000001-planted" ] && echo yes || echo no)"

go_before="$(go_calls)"
rc=0
GO_DAEMON_FORCE_BUILD=1 run_build >"${TMP}/out7.txt" 2>"${TMP}/err7" || rc=$?
equals "GO_DAEMON_FORCE_BUILD=1 成功" "0" "${rc}"
check_no "GO_DAEMON_FORCE_BUILD=1 不命中 cache" "prebuilt cache hit" "${TMP}/err7"
equals "GO_DAEMON_FORCE_BUILD=1 有呼叫 go" "yes" "$([ "$(go_calls)" -gt "${go_before}" ] && echo yes || echo no)"

cached_for() { ls "${GO_DAEMON_PREBUILT_DIR}"/agents-managerd-go-"$1"-* 2>/dev/null | grep -v '\.sha256$' | head -n 1; }
run_dev_build() {
    PATH="${TMP}/bin:${AM_CANARY_DIR:+$AM_CANARY_DIR:}$PATH" \
        bash "${REPO}/scripts/ops/go-daemon-build.sh" --build-web --repo "${REPO}" --out "${OUT}"
}

printf '// change 3\n' >> "${REPO}/godaemon/cmd/agents-managerd-go/main.go"
git -C "${REPO}" commit -qam change-3
SHA3="$(git -C "${REPO}" rev-parse HEAD)"
printf 'scratch\n' > "${REPO}/notes.txt"
rc=0
run_dev_build >"${TMP}/out8.txt" 2>"${TMP}/err8" || rc=$?
equals "godaemon 與 web 以外有未追蹤檔：一般建置成功" "0" "${rc}"
equals "godaemon 與 web 以外有未追蹤檔：產物帶 -dirty" "agents-managerd-go go1.27.4 ${SHA3}-dirty" "$("${OUT}" --version)"
equals "-dirty 的產物不存進乾淨 SHA 的 cache" "" "$(cached_for "${SHA3}")"
rm -f "${REPO}/notes.txt"
rc=0
run_build >"${TMP}/out9.txt" 2>"${TMP}/err9" || rc=$?
equals "同一個 SHA 之後的乾淨建置成功" "0" "${rc}"
equals "同一個 SHA 之後的乾淨建置不帶 -dirty" "agents-managerd-go go1.27.4 ${SHA3}" "$("${OUT}" --version)"
CACHED3="$(cached_for "${SHA3}")"
equals "乾淨建置才存進 cache" "agents-managerd-go go1.27.4 ${SHA3}" "$("${CACHED3}" --version)"

go_before="$(go_calls)"
rc=0
run_build >"${TMP}/out10.txt" 2>"${TMP}/err10" || rc=$?
equals "命中時 stdout 也印出產物路徑" "${OUT}" "$(cat "${TMP}/out10.txt")"
equals "乾淨樹命中 cache 不呼叫 go" "${go_before}" "$(go_calls)"

printf 'scratch\n' > "${REPO}/notes.txt"
rm -f "${OUT}"
rc=0
run_build >"${TMP}/out11.txt" 2>"${TMP}/err11" || rc=$?
equals "cache 有這個 SHA 時，髒樹搭配 --require-clean 仍拒絕" "1" "${rc}"
check "cache 有這個 SHA 時，拒絕訊息指出 --require-clean" "require-clean" "${TMP}/err11"
check_no "cache 有這個 SHA 時，髒樹搭配 --require-clean 不命中" "prebuilt cache hit" "${TMP}/err11"
equals "被拒絕時不留下產物" "no" "$([ -e "${OUT}" ] && echo yes || echo no)"
rc=0
run_dev_build >"${TMP}/out12.txt" 2>"${TMP}/err12" || rc=$?
equals "沒帶 --require-clean 的髒樹照舊命中 cache" "0" "${rc}"
check "沒帶 --require-clean 的髒樹照舊命中 cache（訊息）" "prebuilt cache hit" "${TMP}/err12"
rm -f "${REPO}/notes.txt"

cat > "${CACHED3}" <<EOF_BIN
#!/bin/sh
printf 'agents-managerd-go go1.27.4 %s-dirty\n' "${SHA3}"
EOF_BIN
chmod +x "${CACHED3}"
if command -v sha256sum >/dev/null 2>&1; then
    sha256sum "${CACHED3}" | awk '{print $1}' > "${CACHED3}.sha256"
else
    shasum -a 256 "${CACHED3}" | awk '{print $1}' > "${CACHED3}.sha256"
fi
go_before="$(go_calls)"
rc=0
run_build >"${TMP}/out13.txt" 2>"${TMP}/err13" || rc=$?
equals "cache 裡是 -dirty 的 binary：重建成功" "0" "${rc}"
check_no "cache 裡是 -dirty 的 binary：不命中" "prebuilt cache hit" "${TMP}/err13"
check "cache 裡是 -dirty 的 binary：說明不採用的原因" "不採用" "${TMP}/err13"
equals "cache 裡是 -dirty 的 binary：有呼叫 go" "yes" "$([ "$(go_calls)" -gt "${go_before}" ] && echo yes || echo no)"
equals "cache 裡是 -dirty 的 binary：產物是乾淨的 SHA" "agents-managerd-go go1.27.4 ${SHA3}" "$("${OUT}" --version)"
equals "cache 裡是 -dirty 的 binary：重建後換成乾淨的" "agents-managerd-go go1.27.4 ${SHA3}" "$("${CACHED3}" --version)"

printf '// change 4\n' >> "${REPO}/godaemon/cmd/agents-managerd-go/main.go"
git -C "${REPO}" commit -qam change-4
SHA4="$(git -C "${REPO}" rev-parse HEAD)"
touch "${REPO}/web/dist/index.html"
rc=0
PATH="${TMP}/bin:${AM_CANARY_DIR:+$AM_CANARY_DIR:}$PATH" \
    bash "${REPO}/scripts/ops/go-daemon-build.sh" --require-clean --repo "${REPO}" --out "${OUT}" >"${TMP}/out14.txt" 2>"${TMP}/err14" || rc=$?
equals "沒帶 --build-web 的乾淨建置成功" "0" "${rc}"
equals "沒帶 --build-web 的建置不存進 cache" "" "$(cached_for "${SHA4}")"

echo "${PASS} passed, ${FAIL} failed"
[ "${FAIL}" -eq 0 ]
