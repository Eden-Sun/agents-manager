#!/bin/bash
set -euo pipefail
HERE="$(cd "$(dirname "$0")" && pwd)"
. "$HERE/ops-test-guard.sh"
ops_test_guard
SCRIPT="$HERE/go-daemon-build.sh"
PASS=0
FAIL=0
export GO_DAEMON_PREBUILT_DISABLE=1
. "$HERE/../test-assertions.sh"

TMP="$(mktemp -d "${TMPDIR:-/tmp}/go-daemon-build-test.XXXXXX")"
trap '/bin/rm -rf "${TMP}"' EXIT

setup_repo() {
    local d="$1"
    /bin/rm -rf "${d}"
    mkdir -p "${d}/web/src" "${d}/godaemon/cmd/agents-managerd-go" "${d}/godaemon/internal/webui/dist" "${d}/scripts/ops"
    cp "${SCRIPT}" "${d}/scripts/ops/go-daemon-build.sh"
    chmod +x "${d}/scripts/ops/go-daemon-build.sh"
    printf 'module example.com/test\n' > "${d}/godaemon/go.mod"
    printf 'package main\n' > "${d}/godaemon/cmd/agents-managerd-go/main.go"
    printf '<html><script src="/src/main.tsx"></script></html>\n' > "${d}/web/index.html"
    printf 'console.log("src");\n' > "${d}/web/src/main.tsx"
    printf '/web/dist\n/godaemon/internal/webui/dist/*\n!/godaemon/internal/webui/dist/.gitkeep\n' > "${d}/.gitignore"
    touch "${d}/godaemon/internal/webui/dist/.gitkeep"
    git -C "${d}" init -q
    git -C "${d}" config user.email t@t.invalid
    git -C "${d}" config user.name t
    git -C "${d}" add -A
    git -C "${d}" commit -qm init
}

mkdir -p "${TMP}/bin"
cat > "${TMP}/bin/go" <<'STUB'
#!/bin/bash
set -eu
out=""
ldflags=""
while [ "$#" -gt 0 ]; do
    case "$1" in
        -o) out="$2"; shift 2 ;;
        -ldflags) ldflags="$2"; shift 2 ;;
        *) shift ;;
    esac
done
printf '%s\n' "${ldflags}" > "${FAKE_GO_LOG}"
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
chmod +x "${TMP}/bin/go"

REPO="${TMP}/repo"
export FAKE_GO_LOG="${TMP}/ldflags.log"

setup_repo "${REPO}"
rc=0
GO_BIN="${TMP}/bin/go" bash "${REPO}/scripts/ops/go-daemon-build.sh" --repo "${REPO}" >/dev/null 2>"${TMP}/err" || rc=$?
equals "缺 web/dist 時失敗" "1" "${rc}"
check "錯誤訊息說明缺少 web/dist" "缺少" "${TMP}/err"

mkdir -p "${REPO}/web/dist"
printf '<!doctype html>\n' > "${REPO}/web/dist/index.html"
rc=0
GO_BIN="${TMP}/bin/go" bash "${REPO}/scripts/ops/go-daemon-build.sh" --repo "${REPO}" >/dev/null 2>"${TMP}/err" || rc=$?
equals "空佔位頁 web/dist 時失敗" "1" "${rc}"
check "錯誤訊息說明佔位頁" "佔位頁" "${TMP}/err"

mkdir -p "${REPO}/web/dist/assets"
printf '<html><script src="/assets/app.js"></script></html>\n' > "${REPO}/web/dist/index.html"
printf 'console.log("built");\n' > "${REPO}/web/dist/assets/app file.js"
touch -t 202601010000 "${REPO}/web/dist/index.html"
touch -t 202601020000 "${REPO}/web/index.html" "${REPO}/web/src/main.tsx"
rc=0
GO_BIN="${TMP}/bin/go" bash "${REPO}/scripts/ops/go-daemon-build.sh" --repo "${REPO}" --out "${TMP}/out/agents-managerd-go" >/dev/null 2>"${TMP}/err" || rc=$?
equals "web/dist 比來源檔舊時失敗" "1" "${rc}"
check "錯誤訊息說明過舊" "已過舊" "${TMP}/err"

touch -t 202601030000 "${REPO}/web/dist/index.html"
printf 'stale\n' > "${REPO}/godaemon/internal/webui/dist/stale.js"
OUT="${TMP}/out/agents-managerd-go"
SHA="$(git -C "${REPO}" rev-parse HEAD)"
rc=0
GO_BIN="${TMP}/bin/go" bash "${REPO}/scripts/ops/go-daemon-build.sh" --repo "${REPO}" --out "${OUT}" --require-clean >"${TMP}/out.txt" 2>"${TMP}/err" || rc=$?
equals "乾淨建置成功" "0" "${rc}"
equals "複製 index.html 到 webui/dist" "$(cat "${REPO}/web/dist/index.html")" "$(cat "${REPO}/godaemon/internal/webui/dist/index.html")"
equals "複製含空白資源檔到 webui/dist" "$(cat "${REPO}/web/dist/assets/app file.js")" "$(cat "${REPO}/godaemon/internal/webui/dist/assets/app file.js")"
equals "保留 .gitkeep" "yes" "$([ -e "${REPO}/godaemon/internal/webui/dist/.gitkeep" ] && echo yes || echo no)"
equals "清除 webui/dist 舊殘檔" "no" "$([ -e "${REPO}/godaemon/internal/webui/dist/stale.js" ] && echo yes || echo no)"
equals "產物 --version 含乾淨 40 碼 SHA" "agents-managerd-go go1.27.4 ${SHA}" "$("${OUT}" --version)"

printf 'dirty\n' >> "${REPO}/godaemon/cmd/agents-managerd-go/main.go"
rc=0
GO_BIN="${TMP}/bin/go" bash "${REPO}/scripts/ops/go-daemon-build.sh" --repo "${REPO}" --out "${OUT}" --require-clean >/dev/null 2>"${TMP}/err" || rc=$?
equals "髒樹搭配 --require-clean 拒絕建置" "1" "${rc}"

rc=0
GO_BIN="${TMP}/bin/go" bash "${REPO}/scripts/ops/go-daemon-build.sh" --repo "${REPO}" --out "${OUT}" >/dev/null 2>"${TMP}/err" || rc=$?
equals "髒樹一般建置成功但標記 -dirty" "0" "${rc}"
equals "髒樹產物 --version 帶 -dirty" "agents-managerd-go go1.27.4 ${SHA}-dirty" "$("${OUT}" --version)"

setup_repo "${REPO}"
cat > "${REPO}/scripts/go-remote.sh" <<STUB
#!/bin/bash
set -eu
if [ "\$1" = sh ] && [ "\$2" = -c ]; then
    cd "${REPO}/godaemon"
    PATH="${TMP}/bin:\$PATH" bash -c "\$3"
fi
STUB
chmod +x "${REPO}/scripts/go-remote.sh"
git -C "${REPO}" add scripts/go-remote.sh
git -C "${REPO}" commit -qm add-remote-stub
mkdir -p "${REPO}/web/dist/assets"
printf '<html><script src="/assets/app.js"></script></html>\n' > "${REPO}/web/dist/index.html"
printf 'console.log("remote");\n' > "${REPO}/web/dist/assets/app.js"
touch -t 202601020000 "${REPO}/web/index.html" "${REPO}/web/src/main.tsx"
touch -t 202601030000 "${REPO}/web/dist/index.html"
SHA_REMOTE="$(git -C "${REPO}" rev-parse HEAD)"
OUT_REMOTE="${TMP}/out-remote/agents-managerd-go"
rc=0
bash "${REPO}/scripts/ops/go-daemon-build.sh" --repo "${REPO}" --out "${OUT_REMOTE}" --remote --require-clean >/dev/null 2>"${TMP}/err" || rc=$?
equals "--remote 建置取回產物成功" "0" "${rc}"
equals "--remote 產物帶入正確 SHA" "agents-managerd-go go1.27.4 ${SHA_REMOTE}" "$("${OUT_REMOTE}" --version)"

setup_repo "${REPO}"
cp "$HERE/build-web-bundle.py" "${REPO}/scripts/ops/"
for tool in cat chmod dirname git grep head ln mkdir mktemp mv python3 rmdir sed tr uname; do
    ln -s "$(command -v "$tool")" "${TMP}/bin/$tool"
done
cat > "${TMP}/bin/bun" <<'STUB'
#!/bin/bash
set -eu
if [ "${0##*/}" = node ]; then
    printf 'bun' > "$NODE_LOG"
elif [ "$1" = run ]; then
    node
    mkdir -p "$4"
    printf '<script></script>' > "$4/index.html"
fi
STUB
chmod +x "${TMP}/bin/bun"
export NODE_LOG="${TMP}/node.log"
rc=0
PATH="${TMP}/bin${AM_CANARY_DIR:+:$AM_CANARY_DIR}" /bin/bash "${REPO}/scripts/ops/go-daemon-build.sh" --build-web --out "$OUT" >/dev/null 2>"${TMP}/err" || rc=$?
equals "缺 node 時用 Bun 建置網頁" "0" "$rc"
equals "網頁建置能透過 node 執行 Bun" "bun" "$(cat "$NODE_LOG")"
printf '#!/bin/bash\nprintf node > "$NODE_LOG"\n' > "${TMP}/bin/node"
chmod +x "${TMP}/bin/node"
: > "$NODE_LOG"
GO_DAEMON_FORCE_WEB=1 PATH="${TMP}/bin${AM_CANARY_DIR:+:$AM_CANARY_DIR}" /bin/bash "${REPO}/scripts/ops/go-daemon-build.sh" --build-web --out "$OUT" >/dev/null
equals "保留既有 node" "node" "$(cat "$NODE_LOG")"

setup_repo "${REPO}"
cp "$HERE/build-web-bundle.py" "${REPO}/scripts/ops/"
cat > "${TMP}/bin/bun" <<'STUB'
#!/bin/bash
set -eu
if [ "${1:-}" = --version ]; then echo "1.2.3"; exit 0; fi
echo "call $*" >> "$BUN_LOG"
if [ "$1" = run ]; then
    mkdir -p "$4"
    printf '<script src="/app.js"></script>\n' > "$4/index.html"
    printf 'console.log("v1");\n' > "$4/app.js"
fi
STUB
printf '#!/bin/bash\nexit 0\n' > "${TMP}/bin/node"
chmod +x "${TMP}/bin/bun" "${TMP}/bin/node"
export BUN_LOG="${TMP}/bun.log"
: > "$BUN_LOG"
run_stamp_build() {
    GO_BIN="${TMP}/bin/go" BUN_BIN="${TMP}/bin/bun" PATH="${TMP}/bin:${AM_CANARY_DIR:+$AM_CANARY_DIR:}$PATH" \
        bash "${REPO}/scripts/ops/go-daemon-build.sh" --build-web --repo "${REPO}" --out "${TMP}/out/agents-managerd-go" >/dev/null 2>"${TMP}/err"
}
bun_calls() { wc -l < "$BUN_LOG" | tr -d ' '; }
STAMP="${REPO}/web/dist/.web-tree-hash"

run_stamp_build
equals "stamp：第一次建置呼叫 bun 兩次（install+build）" "2" "$(bun_calls)"
check "stamp 含有 tree/dist/builder 三行" "^tree=" "${STAMP}"
check "stamp dist 行是 64 碼 hash" "^dist=[0-9a-f]\{64\}$" "${STAMP}"
check "stamp builder 行存在" "^builder=" "${STAMP}"
equals "stamp 不被嵌進 embed 目錄" "no" "$([ -e "${REPO}/godaemon/internal/webui/dist/.web-tree-hash" ] && echo yes || echo no)"

run_stamp_build
equals "stamp：內容與版本相符時沿用 dist（不再呼叫 bun）" "2" "$(bun_calls)"
check "沿用訊息說明 dist 內容相符" "dist 內容與建置器版本相符" "${TMP}/err"

printf 'console.log("edited");\n' > "${REPO}/web/dist/app.js"
run_stamp_build
equals "stamp：dist 被改過就重建" "4" "$(bun_calls)"
equals "stamp：重建後 dist 被改回建置內容" 'console.log("v1");' "$(cat "${REPO}/web/dist/app.js")"

rm -f "${REPO}/web/dist/app.js"
run_stamp_build
equals "stamp：dist 缺檔就重建" "6" "$(bun_calls)"

printf '\n# builder change\n' >> "${REPO}/scripts/ops/build-web-bundle.py"
run_stamp_build
equals "stamp：builder 內容變了就重建" "8" "$(bun_calls)"

sed -i 's/echo "1.2.3"/echo "9.9.9"/' "${TMP}/bin/bun"
run_stamp_build
equals "stamp：bun 版本變了就重建" "10" "$(bun_calls)"

printf 'console.log("v2");\n' >> "${REPO}/web/src/main.tsx"
git -C "${REPO}" commit -qam change-web-src
run_stamp_build
equals "stamp：web tree 變了就重建" "12" "$(bun_calls)"

rm -f "${STAMP}" "${REPO}/web/dist/app.js"
run_stamp_build
equals "stamp：stamp 遺失（中斷建置模擬）就重建" "14" "$(bun_calls)"
check "stamp：重建後 stamp 重新寫入" "^dist=" "${STAMP}"

GO_BIN="${TMP}/bin/go" BUN_BIN="${TMP}/bin/bun" GO_DAEMON_FORCE_WEB=1 PATH="${TMP}/bin:${AM_CANARY_DIR:+$AM_CANARY_DIR:}$PATH" \
    bash "${REPO}/scripts/ops/go-daemon-build.sh" --build-web --repo "${REPO}" --out "${TMP}/out/agents-managerd-go" >/dev/null 2>"${TMP}/err"
equals "stamp：GO_DAEMON_FORCE_WEB=1 強制重建" "16" "$(bun_calls)"

echo "${PASS} passed, ${FAIL} failed"
[ "${FAIL}" -eq 0 ]
