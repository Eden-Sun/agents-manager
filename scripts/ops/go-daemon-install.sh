#!/bin/bash
set -euo pipefail

SELF_DIR="$(cd "$(dirname "$0")" && pwd)"
REPO="${AGM_REPO:-$(cd "${SELF_DIR}/../.." && pwd)}"
BIN=""
DEST=""
ALLOW_DIRTY=0
STAGE_TMP=""

usage() {
    cat >&2 <<'EOF'
usage: go-daemon-install.sh --bin <path> [--repo <dir>] [--dest <path>] [--allow-dirty]
EOF
}

require_value() {
    if [ "$#" -lt 2 ] || [ -z "${2:-}" ]; then
        usage
        exit 2
    fi
}

cleanup() {
    if [ -n "${STAGE_TMP}" ] && [ -f "${STAGE_TMP}" ]; then
        /bin/rm -f "${STAGE_TMP}"
    fi
}
trap cleanup EXIT

hash256() {
    if command -v shasum >/dev/null 2>&1; then
        shasum -a 256 "$1" | awk '{print $1}'
    else
        sha256sum "$1" | awk '{print $1}'
    fi
}

while [ "$#" -gt 0 ]; do
    case "$1" in
        --bin) require_value "$@"; BIN="$2"; shift 2 ;;
        --repo) require_value "$@"; REPO="$2"; shift 2 ;;
        --dest) require_value "$@"; DEST="$2"; shift 2 ;;
        --allow-dirty) ALLOW_DIRTY=1; shift ;;
        -h | --help) usage; exit 0 ;;
        *) echo "go-daemon-install: unknown argument: $1" >&2; usage; exit 2 ;;
    esac
done

[ -n "${BIN}" ] || { usage; exit 2; }
[ -f "${BIN}" ] && [ -x "${BIN}" ] || {
    echo "go-daemon-install: 找不到可執行的來源 binary：${BIN}" >&2
    exit 1
}

if [ -z "${DEST}" ]; then
    DEST="${REPO}/target/release/agents-managerd-go"
fi
[ ! -L "${DEST}" ] || {
    echo "go-daemon-install: 目的路徑 ${DEST} 是 symlink，拒絕覆蓋" >&2
    exit 1
}

VER_LINE="$("${BIN}" --version 2>/dev/null | head -n 1 || true)"
V_NAME=""; V_GO=""; V_SHA=""; V_EXTRA=""
read -r V_NAME V_GO V_SHA V_EXTRA <<EOF_VER
${VER_LINE}
EOF_VER
[ "${V_NAME}" = "agents-managerd-go" ] && [ -z "${V_EXTRA}" ] && [ -n "${V_SHA}" ] || {
    echo "go-daemon-install: --version 格式不對（'${VER_LINE}'）" >&2
    exit 1
}
CLEAN_SHA="${V_SHA%-dirty}"
if [ "${CLEAN_SHA}" != "${V_SHA}" ] && [ "${ALLOW_DIRTY}" != 1 ]; then
    echo "go-daemon-install: 拒絕安裝髒樹建置的 binary（${V_SHA}）；加 --allow-dirty 才放行" >&2
    exit 1
fi
case "${CLEAN_SHA}" in
    '' | *[!0123456789abcdef]*)
        echo "go-daemon-install: binary 沒有有效 40 碼 SHA（'${V_SHA}'）" >&2
        exit 1
        ;;
esac
[ "${#CLEAN_SHA}" -eq 40 ] || {
    echo "go-daemon-install: binary SHA 長度不是 40 碼（'${V_SHA}'）" >&2
    exit 1
}

DEST_DIR="$(dirname "${DEST}")"
mkdir -p "${DEST_DIR}"
SRC_HASH="$(hash256 "${BIN}")"
STAGE_TMP="$(mktemp "${DEST}.new.XXXXXX")"
cp "${BIN}" "${STAGE_TMP}"
chmod 755 "${STAGE_TMP}"
TMP_HASH="$(hash256 "${STAGE_TMP}")"
[ "${TMP_HASH}" = "${SRC_HASH}" ] || {
    echo "go-daemon-install: 複製驗證 sha256 不符（${TMP_HASH} != ${SRC_HASH}）" >&2
    exit 1
}
mv -f "${STAGE_TMP}" "${DEST}"
STAGE_TMP=""

INSTALLED_VER="$("${DEST}" --version 2>/dev/null | head -n 1 || true)"
[ "${INSTALLED_VER}" = "${VER_LINE}" ] || {
    echo "go-daemon-install: 安裝後 --version 驗證失敗（'${INSTALLED_VER}' != '${VER_LINE}'）" >&2
    exit 1
}

printf '%s\n' "${DEST}"
