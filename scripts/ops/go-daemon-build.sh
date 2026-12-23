#!/bin/bash
set -euo pipefail

SELF_DIR="$(cd "$(dirname "$0")" && pwd)"
REPO="$(cd "${SELF_DIR}/../.." && pwd)"
OUT=""
BUILD_WEB=0
REMOTE=0
REQUIRE_CLEAN=0
GO_BIN="${GO_BIN:-go}"
BUN_BIN="${BUN_BIN:-bun}"
PYTHON_BIN="${PYTHON_BIN:-python3}"
GIT_BIN="${GIT_BIN:-git}"
TARGET_GOOS="${GOOS:-}"
TARGET_GOARCH="${GOARCH:-}"
STAGE_TMP=""
GO_PREWARM_PID=""

usage() {
    cat >&2 <<'EOF'
usage: go-daemon-build.sh [--repo <dir>] [--out <path>] [--build-web] [--remote] [--require-clean] [--goos <os>] [--goarch <arch>]
EOF
}

require_value() {
    if [ "$#" -lt 2 ] || [ -z "${2:-}" ]; then
        usage
        exit 2
    fi
}

cleanup() {
    if [ -n "${GO_PREWARM_PID}" ]; then
        kill "${GO_PREWARM_PID}" 2>/dev/null || true
        wait "${GO_PREWARM_PID}" 2>/dev/null || true
    fi
    if [ -n "${STAGE_TMP}" ] && [ -f "${STAGE_TMP}" ]; then
        /bin/rm -f "${STAGE_TMP}"
    fi
}
trap cleanup EXIT

dist_content_hash() {
    "${PYTHON_BIN}" - "$1" <<'PY'
import hashlib, os, sys
from pathlib import Path
root = Path(sys.argv[1])
h = hashlib.sha256()
found = []
for cur, dirs, files in os.walk(root):
    dirs.sort()
    for name in sorted(files):
        rel = (Path(cur) / name).relative_to(root)
        if str(rel) == ".web-tree-hash" or str(rel).startswith(".web-tree-hash.tmp."):
            continue
        found.append(rel)
for rel in sorted(found, key=lambda x: str(x)):
    data = (root / rel).read_bytes()
    h.update(str(rel).encode()); h.update(b"\0"); h.update(str(len(data)).encode()); h.update(b"\0"); h.update(data)
print(h.hexdigest())
PY
}

PREBUILT_DIR="${GO_DAEMON_PREBUILT_DIR:-${XDG_CACHE_HOME:-$HOME/.cache}/agents-manager/prebuilt}"
PREBUILT_ELIGIBLE=0
PREBUILT_KEY=""
PREBUILT_SHA=""

file_sha256() {
    if command -v sha256sum >/dev/null 2>&1; then
        sha256sum "$1" 2>/dev/null | awk '{print $1}'
    elif command -v shasum >/dev/null 2>&1; then
        shasum -a 256 "$1" 2>/dev/null | awk '{print $1}'
    else
        return 1
    fi
}

prebuilt_prune() {
    [ -d "${PREBUILT_DIR}" ] || return 0
    local n=0 f
    ls -t "${PREBUILT_DIR}"/agents-managerd-go-* 2>/dev/null | while IFS= read -r f; do
        case "${f}" in
            *.sha256 | *.tmp.*) continue ;;
        esac
        n=$((n + 1))
        if [ "${n}" -gt 5 ]; then
            rm -f "${f}" "${f}.sha256"
        fi
    done
    return 0
}

prebuilt_save() {
    [ "${PREBUILT_ELIGIBLE}" = 1 ] || return 0
    local now_sha cached tmp_bin tmp_sha sum
    now_sha="$("${GIT_BIN}" -C "${REPO}" rev-parse HEAD 2>/dev/null || true)"
    [ "${now_sha}" = "${PREBUILT_SHA}" ] || return 0
    [ "${MODIFIED}" = false ] || return 0
    [ -z "$("${GIT_BIN}" -C "${REPO}" status --porcelain -- godaemon web 2>/dev/null || true)" ] || return 0
    mkdir -p "${PREBUILT_DIR}" || return 0
    cached="${PREBUILT_DIR}/${PREBUILT_KEY}"
    tmp_bin="$(mktemp "${PREBUILT_DIR}/.tmp.${PREBUILT_KEY}.XXXXXX")" || return 0
    cp "${OUT}" "${tmp_bin}" || { rm -f "${tmp_bin}"; return 0; }
    chmod 755 "${tmp_bin}" || { rm -f "${tmp_bin}"; return 0; }
    sum="$(file_sha256 "${tmp_bin}" || true)"
    if [ -z "${sum}" ]; then
        rm -f "${tmp_bin}"
        return 0
    fi
    mv -f "${tmp_bin}" "${cached}" || return 0
    tmp_sha="$(mktemp "${PREBUILT_DIR}/.tmp.${PREBUILT_KEY}.sha.XXXXXX")" || return 0
    printf '%s\n' "${sum}" > "${tmp_sha}" || { rm -f "${tmp_sha}"; return 0; }
    mv -f "${tmp_sha}" "${cached}.sha256" || return 0
    prebuilt_prune || true
    return 0
}

can_run_local() {
    local host_os host_arch
    host_os="$(uname -s | tr '[:upper:]' '[:lower:]')"
    host_arch="$(uname -m)"
    case "${host_arch}" in
        x86_64) host_arch=amd64 ;;
        aarch64 | arm64) host_arch=arm64 ;;
    esac
    if [ -n "${TARGET_GOOS}" ] && [ "${TARGET_GOOS}" != "${host_os}" ]; then return 1; fi
    if [ -n "${TARGET_GOARCH}" ] && [ "${TARGET_GOARCH}" != "${host_arch}" ]; then return 1; fi
    if [ "${REMOTE}" = 1 ] && [ -z "${TARGET_GOOS}" ] && [ "${host_os}" != linux ]; then return 1; fi
    return 0
}

version_is() {
    local v_name="" v_go="" v_sha="" v_extra=""
    VER_LINE="$("$1" --version 2>/dev/null | head -n 1 || true)"
    read -r v_name v_go v_sha v_extra <<EOF_VER
${VER_LINE}
EOF_VER
    [ "${v_name}" = "agents-managerd-go" ] && [ -z "${v_extra}" ] && [ "${v_sha}" = "$2" ]
}

builder_stamp() {
    local script_path="$1" sum ver
    [ -f "${script_path}" ] || return 1
    sum="$("${PYTHON_BIN}" -c 'import hashlib,sys;print(hashlib.sha256(open(sys.argv[1],"rb").read()).hexdigest())' "${script_path}" 2>/dev/null)" || return 1
    ver="unknown"
    if [ -x "${BUN_BIN}" ] || command -v "${BUN_BIN}" >/dev/null 2>&1; then
        ver="$("${BUN_BIN}" --version 2>/dev/null | head -n 1 || true)"
        [ -n "${ver}" ] || ver="unknown"
    fi
    printf '%s+%s' "${sum}" "${ver}"
}

while [ "$#" -gt 0 ]; do
    case "$1" in
        --repo) require_value "$@"; REPO="$2"; shift 2 ;;
        --out) require_value "$@"; OUT="$2"; shift 2 ;;
        --build-web) BUILD_WEB=1; shift ;;
        --remote) REMOTE=1; shift ;;
        --require-clean) REQUIRE_CLEAN=1; shift ;;
        --goos) require_value "$@"; TARGET_GOOS="$2"; shift 2 ;;
        --goarch) require_value "$@"; TARGET_GOARCH="$2"; shift 2 ;;
        -h | --help) usage; exit 0 ;;
        *) echo "go-daemon-build: unknown argument: $1" >&2; usage; exit 2 ;;
    esac
done

[ -d "${REPO}/godaemon" ] && [ -f "${REPO}/godaemon/go.mod" ] || {
    echo "go-daemon-build: ${REPO} 沒有 godaemon/go.mod" >&2
    exit 2
}
"${GIT_BIN}" -C "${REPO}" rev-parse --git-dir >/dev/null 2>&1 || {
    echo "go-daemon-build: ${REPO} 不是 git checkout，讀不到 commit SHA" >&2
    exit 2
}

if [ -z "${OUT}" ]; then
    OUT="${REPO}/target/release/agents-managerd-go"
fi

if [ "${GO_DAEMON_PREBUILT_DISABLE:-0}" != 1 ] && [ "${GO_DAEMON_FORCE_BUILD:-0}" != 1 ] && [ "${GO_DAEMON_FORCE_WEB:-0}" != 1 ]; then
    PREBUILT_SHA="$("${GIT_BIN}" -C "${REPO}" rev-parse HEAD 2>/dev/null || true)"
    case "${PREBUILT_SHA}" in
        [0-9a-f]*)
            if [ "${#PREBUILT_SHA}" -eq 40 ] && [ -z "$("${GIT_BIN}" -C "${REPO}" status --porcelain -- godaemon web 2>/dev/null || true)" ]; then
                p_os="${TARGET_GOOS}"
                p_arch="${TARGET_GOARCH}"
                if [ -z "${p_os}" ] || [ -z "${p_arch}" ]; then
                    h_os="$(uname -s | tr '[:upper:]' '[:lower:]')"
                    h_arch="$(uname -m)"
                    case "${h_arch}" in
                        x86_64) h_arch=amd64 ;;
                        aarch64 | arm64) h_arch=arm64 ;;
                    esac
                    [ -n "${p_os}" ] || p_os="${h_os}"
                    [ -n "${p_arch}" ] || p_arch="${h_arch}"
                fi
                PREBUILT_KEY="agents-managerd-go-${PREBUILT_SHA}-${p_os}-${p_arch}"
                PREBUILT_ELIGIBLE=1
                cached="${PREBUILT_DIR}/${PREBUILT_KEY}"
                if [ -f "${cached}" ] && [ -f "${cached}.sha256" ]; then
                    want="$(file_sha256 "${cached}" || true)"
                    have="$(tr -d '[:space:]' < "${cached}.sha256" 2>/dev/null || true)"
                    if [ -z "${want}" ] || [ "${want}" != "${have}" ]; then
                        :
                    elif [ "${REQUIRE_CLEAN}" = 1 ] && [ -n "$("${GIT_BIN}" -C "${REPO}" --no-optional-locks status --porcelain 2>&1 || echo failed)" ]; then
                        :
                    elif can_run_local && ! version_is "${cached}" "${PREBUILT_SHA}"; then
                        printf 'go-daemon-build: prebuilt cache 的 --version 不是 %s（實際 %s），不採用、重新建置\n' "${PREBUILT_SHA}" "'${VER_LINE}'" >&2
                    else
                        mkdir -p "$(dirname "${OUT}")"
                        STAGE_TMP="$(mktemp "${OUT}.tmp.XXXXXX")"
                        cp "${cached}" "${STAGE_TMP}"
                        chmod 755 "${STAGE_TMP}"
                        mv -f "${STAGE_TMP}" "${OUT}"
                        STAGE_TMP=""
                        printf 'go-daemon-build: prebuilt cache hit (%.12s), skipping build\n' "${PREBUILT_SHA}" >&2
                        printf '%s\n' "${OUT}"
                        exit 0
                    fi
                fi
            fi
            ;;
    esac
fi

if [ "${BUILD_WEB}" = 1 ]; then
    WEB_HASH_FILE="${REPO}/web/dist/.web-tree-hash"
    WEB_BUILDER="${SELF_DIR}/build-web-bundle.py"
    [ -r "${WEB_BUILDER}" ] || WEB_BUILDER="${REPO}/scripts/ops/build-web-bundle.py"
    web_tree="$(git -C "${REPO}" rev-parse HEAD:web 2>/dev/null || true)"
    web_dirty="$(git -C "${REPO}" status --porcelain -- web 2>/dev/null || true)"
    stamp_ok=0
    if [ "${GO_DAEMON_FORCE_WEB:-0}" != 1 ] \
        && [ -n "${web_tree}" ] \
        && [ -z "${web_dirty}" ] \
        && [ -f "${WEB_HASH_FILE}" ] \
        && [ -f "${REPO}/web/dist/index.html" ] \
        && grep -qi '<script' "${REPO}/web/dist/index.html"; then
        t_tree="$(sed -n 's/^tree=//p' "${WEB_HASH_FILE}" 2>/dev/null | head -n 1 || true)"
        t_dist="$(sed -n 's/^dist=//p' "${WEB_HASH_FILE}" 2>/dev/null | head -n 1 || true)"
        t_builder="$(sed -n 's/^builder=//p' "${WEB_HASH_FILE}" 2>/dev/null | head -n 1 || true)"
        want_dist="$(dist_content_hash "${REPO}/web/dist" 2>/dev/null || true)"
        want_builder="$(builder_stamp "${WEB_BUILDER}" 2>/dev/null || true)"
        if [ "${t_tree}" = "${web_tree}" ] && [ -n "${t_dist}" ] && [ "${t_dist}" = "${want_dist}" ] \
            && [ -n "${want_builder}" ] && [ "${t_builder}" = "${want_builder}" ]; then
            stamp_ok=1
        fi
    fi
    if [ "${stamp_ok}" = 1 ]; then
        printf 'go-daemon-build: web/ 未變動（tree %.12s）且 dist 內容與建置器版本相符，沿用現有 web/dist\n' "${web_tree}" >&2
    else
        if [ "${REMOTE}" = 0 ]; then
            (
                cd "${REPO}/godaemon"
                GOOS="${TARGET_GOOS}" GOARCH="${TARGET_GOARCH}" "${GO_BIN}" build ./internal/... >/dev/null 2>&1 || true
            ) &
            GO_PREWARM_PID=$!
        fi
        (
            if ! command -v node >/dev/null 2>&1; then
                bun_path="$(type -P "$BUN_BIN")" || {
                    echo "go-daemon-build: --build-web 找不到 Bun，請設定 BUN_BIN 或加入 PATH" >&2
                    exit 1
                }
                case "$bun_path" in /*) ;; *) bun_path="$PWD/$bun_path" ;; esac
                node_dir="$(mktemp -d "${TMPDIR:-/tmp}/go-daemon-node.XXXXXX")"
                trap '/bin/rm -f "${node_dir:?}/node"; rmdir "$node_dir"' EXIT
                ln -s "$bun_path" "$node_dir/node"
                export PATH="$node_dir:$PATH"
                BUN_BIN="$bun_path"
            fi
            "${PYTHON_BIN}" "${WEB_BUILDER}" --web "${REPO}/web" --bun "${BUN_BIN}"
        )
        if [ -n "${GO_PREWARM_PID}" ]; then
            wait "${GO_PREWARM_PID}" 2>/dev/null || true
            GO_PREWARM_PID=""
        fi
        if [ -n "${web_tree}" ] && [ -z "${web_dirty}" ] && [ -d "${REPO}/web/dist" ]; then
            stamp_tmp="$(mktemp "${WEB_HASH_FILE}.tmp.XXXXXX")"
            {
                printf 'tree=%s\n' "${web_tree}"
                printf 'dist=%s\n' "$(dist_content_hash "${REPO}/web/dist")"
                printf 'builder=%s\n' "$(builder_stamp "${WEB_BUILDER}")"
            } > "${stamp_tmp}"
            mv -f "${stamp_tmp}" "${WEB_HASH_FILE}"
        fi
    fi
fi

WEB_DIST="${REPO}/web/dist"
WEB_INDEX="${WEB_DIST}/index.html"
[ -f "${WEB_INDEX}" ] || {
    echo "go-daemon-build: 缺少 ${WEB_INDEX}（先在 web/ 建置前端，或加 --build-web）" >&2
    exit 1
}
grep -qi '<script' "${WEB_INDEX}" || {
    echo "go-daemon-build: ${WEB_INDEX} 是空佔位頁（缺少 <script），拒絕嵌入" >&2
    exit 1
}

if [ "${BUILD_WEB}" = 0 ]; then
    NEWER_FILES="$(find "${REPO}/web" \
        \( -path "${REPO}/web/dist" -o -path "${REPO}/web/node_modules" -o -name '.dist-stage-*' \) -prune \
        -o -type f -newer "${WEB_INDEX}" -print | head -n 5)"
    if [ -n "${NEWER_FILES}" ]; then
        printf 'go-daemon-build: %s 已過舊（有較新的前端來源檔）：\n%s\n' "${WEB_INDEX}" "${NEWER_FILES}" >&2
        exit 1
    fi
fi

EMBED_DIST="${REPO}/godaemon/internal/webui/dist"
"${PYTHON_BIN}" - "${WEB_DIST}" "${EMBED_DIST}" <<'PY'
import os
import shutil
import sys
from pathlib import Path

src = Path(sys.argv[1])
dst = Path(sys.argv[2])
dst.mkdir(parents=True, exist_ok=True)

def inv(root, ignore_gitkeep=False, ignore_stamp=False):
    files, dirs = set(), set()
    for cur, dnames, fnames in os.walk(root):
        rel = Path(cur).relative_to(root)
        for d in dnames:
            dirs.add(rel / d)
        for f in fnames:
            if ignore_gitkeep and rel == Path(".") and f == ".gitkeep":
                continue
            if ignore_stamp and rel == Path(".") and (f == ".web-tree-hash" or f.startswith(".web-tree-hash.tmp.")):
                continue
            files.add(rel / f)
    return files, dirs

src_files, src_dirs = inv(src, ignore_stamp=True)
if Path(".") / "index.html" not in src_files:
    raise SystemExit("web/dist missing index.html")

dst_files, dst_dirs = inv(dst, ignore_gitkeep=True)
for p in sorted(dst_files - src_files):
    (dst / p).unlink()
for p in sorted(dst_dirs - src_dirs, key=lambda x: len(x.parts), reverse=True):
    target = dst / p
    if target.is_dir():
        target.rmdir()
for p in sorted(src_dirs, key=lambda x: len(x.parts)):
    (dst / p).mkdir(exist_ok=True)
for p in sorted(src_files):
    shutil.copy2(src / p, dst / p)

got_files, got_dirs = inv(dst, ignore_gitkeep=True)
if got_files != src_files or got_dirs != src_dirs:
    raise SystemExit("webui/dist inventory mismatch after sync")
for p in sorted(src_files):
    if (src / p).read_bytes() != (dst / p).read_bytes():
        raise SystemExit(f"webui/dist byte mismatch for {p}")
PY

SHA="$("${GIT_BIN}" -C "${REPO}" rev-parse HEAD 2>/dev/null || true)"
case "${SHA}" in
    '' | *[!0123456789abcdef]*)
        echo "go-daemon-build: 無效的 HEAD commit '${SHA}'" >&2
        exit 1
        ;;
esac
[ "${#SHA}" -eq 40 ] || {
    echo "go-daemon-build: HEAD commit 長度不是 40 碼：'${SHA}'" >&2
    exit 1
}

if ! GIT_STATUS="$("${GIT_BIN}" -C "${REPO}" --no-optional-locks status --porcelain 2>&1)"; then
    echo "go-daemon-build: git status 失敗，無法確認工作樹是否乾淨：${GIT_STATUS}" >&2
    exit 1
fi
if [ -n "${GIT_STATUS}" ]; then
    MODIFIED=true
    if [ "${REQUIRE_CLEAN}" = 1 ]; then
        echo "go-daemon-build: 工作樹有未提交改動（--require-clean 拒絕建置）" >&2
        exit 1
    fi
    echo "go-daemon-build: WARN 工作樹有未提交改動，執行檔將標註 -dirty" >&2
else
    MODIFIED=false
fi

LDFLAGS="-X github.com/Eden-Sun/agents-manager/godaemon/internal/buildid.Revision=${SHA} -X github.com/Eden-Sun/agents-manager/godaemon/internal/buildid.Modified=${MODIFIED}"

OUT_DIR="$(dirname "${OUT}")"
mkdir -p "${OUT_DIR}"
STAGE_TMP="$(mktemp "${OUT}.tmp.XXXXXX")"

if [ "${REMOTE}" = 1 ]; then
    GO_REMOTE_SCRIPT="${SELF_DIR}/../go-remote.sh"
    [ -x "${GO_REMOTE_SCRIPT}" ] || GO_REMOTE_SCRIPT="${REPO}/scripts/go-remote.sh"
    [ -r "${GO_REMOTE_SCRIPT}" ] || {
        echo "go-daemon-build: 找不到 ${GO_REMOTE_SCRIPT}" >&2
        exit 2
    }
    REMOTE_CMD='set -eu; '
    if [ -n "${TARGET_GOOS}" ]; then
        REMOTE_CMD="${REMOTE_CMD}export GOOS=$(printf '%q' "${TARGET_GOOS}"); "
    fi
    if [ -n "${TARGET_GOARCH}" ]; then
        REMOTE_CMD="${REMOTE_CMD}export GOARCH=$(printf '%q' "${TARGET_GOARCH}"); "
    fi
    REMOTE_CMD="${REMOTE_CMD}out=.agm-go-build-out.\$\$; trap 'rm -f \"\${out}\"' EXIT; go build -ldflags $(printf '%q' "${LDFLAGS}") -o \"\${out}\" ./cmd/agents-managerd-go >&2; cat \"\${out}\""
    (cd "${REPO}" && bash "${GO_REMOTE_SCRIPT}" sh -c "${REMOTE_CMD}") > "${STAGE_TMP}"
else
    (
        cd "${REPO}/godaemon"
        if [ -n "${TARGET_GOOS}" ]; then export GOOS="${TARGET_GOOS}"; fi
        if [ -n "${TARGET_GOARCH}" ]; then export GOARCH="${TARGET_GOARCH}"; fi
        "${GO_BIN}" build -ldflags "${LDFLAGS}" -o "${STAGE_TMP}" ./cmd/agents-managerd-go
    )
fi

[ -s "${STAGE_TMP}" ] || {
    echo "go-daemon-build: 建置產物為空 ${STAGE_TMP}" >&2
    exit 1
}
chmod 755 "${STAGE_TMP}"

if can_run_local; then
    WANT_VER="${SHA}"
    if [ "${MODIFIED}" = true ]; then WANT_VER="${SHA}-dirty"; fi
    if ! version_is "${STAGE_TMP}" "${WANT_VER}"; then
        echo "go-daemon-build: 產物 --version 驗證失敗（預期 '${WANT_VER}'，實際 '${VER_LINE}'）" >&2
        exit 1
    fi
fi

mv -f "${STAGE_TMP}" "${OUT}"
STAGE_TMP=""
prebuilt_save || true
GO_PREWARM_PID=""
printf '%s\n' "${OUT}"
