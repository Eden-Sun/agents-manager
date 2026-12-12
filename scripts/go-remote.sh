#!/usr/bin/env bash
set -euo pipefail

usage() {
    cat >&2 <<'EOF'
用法：scripts/go-remote.sh [--probe | --sync-only | --no-sync] [--] <指令> [參數…]
  把目前工作樹（已追蹤＋未提交＋未追蹤未忽略；godaemon/ 以外的圖片字型等媒體檔不送）送到遠端建置機，在遠端 godaemon/ 下執行指令，原樣帶回輸出與結束碼。
  會編出 agents-managerd-go 的指令另外送 godaemon/internal/webui/dist（被 .gitignore 排除的網頁檔）；遠端沒有 index.html 時印警告。
  --probe      只測試連線（連得上 exit 0）
  --sync-only  只同步工作樹，不執行指令
  --no-sync    不重送，直接用上次同步的目錄執行
設定：AGM_GO_REMOTE（user@host）、AGM_GO_REMOTE_SSH_OPTS（額外 ssh 參數）；
  或寫在 repo 外的 ${AGM_GO_REMOTE_ENV:-~/.config/agents-manager/go-remote.env}（不存在就當沒設定）。
結束碼：3 未設定 AGM_GO_REMOTE；75 遠端連不上；其餘為遠端指令的結束碼。
EOF
}

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
conf="${AGM_GO_REMOTE_ENV:-$HOME/.config/agents-manager/go-remote.env}"
if [ -f "$conf" ]; then
    # shellcheck disable=SC1090
    . "$conf"
fi

mode=run
case "${1:-}" in
    --probe) mode=probe; shift ;;
    --sync-only) mode=sync; shift ;;
    --no-sync) mode=nosync; shift ;;
    -h | --help) usage; exit 0 ;;
esac
[ "${1:-}" = -- ] && shift
if [ "$mode" = run ] || [ "$mode" = nosync ]; then
    [ "$#" -gt 0 ] || { usage; exit 2; }
fi

remote="${AGM_GO_REMOTE:-}"
if [ -z "$remote" ]; then
    echo "go-remote: 未設定 AGM_GO_REMOTE（user@host），也沒有 ${conf}" >&2
    exit 3
fi
read -r -a ssh_opts <<<"${AGM_GO_REMOTE_SSH_OPTS:-}"
rssh() { ssh -o BatchMode=yes -o ConnectTimeout=10 "${ssh_opts[@]}" "$remote" "$@"; }

if ! remote_zstd="$(timeout 20 ssh -o BatchMode=yes -o ConnectTimeout=10 "${ssh_opts[@]}" "$remote" 'command -v zstd >/dev/null 2>&1 && echo yes || echo no' </dev/null)"; then
    echo "go-remote: 遠端建置機連不上（ssh 20 秒內沒回應或失敗；Tailscale SSH 可能在等額外驗證）" >&2
    exit 75
fi
[ "$mode" = probe ] && exit 0

dist=godaemon/internal/webui/dist
norm_dir() {
    local IFS=/ part out=()
    set -f
    for part in $1; do
        case "$part" in
            '' | .) ;;
            ..) [ "${#out[@]}" -gt 0 ] && unset "out[$((${#out[@]} - 1))]" ;;
            *) out+=("$part") ;;
        esac
    done
    set +f
    printf '%s' "${out[*]-}"
}

webbase=
builds_web() {
    local target=cmd/agents-managerd-go base="$webbase" sub='' out='' pkgs=() pkg line words old hit=1
    while [ "$#" -gt 0 ] && [ "${1##*/}" != go ]; do
        case "${1##*/}" in
            sh | bash | zsh)
                while [ "$#" -gt 1 ]; do
                    case "$1" in -c | -[a-z]*c) break ;; esac
                    shift
                done
                [ "$#" -gt 1 ] || return 1
                old="$webbase"
                while IFS= read -r line; do
                    read -r -a words <<<"${line//[\"\'()]/ }"
                    [ "${#words[@]}" -gt 0 ] || continue
                    if [ "${words[0]}" = cd ]; then
                        webbase="$(norm_dir "$webbase/${words[1]-}")"
                    elif builds_web "${words[@]}"; then
                        hit=0
                    fi
                done <<<"$(printf '%s\n' "$2" | tr ';&|' '\n\n\n')"
                webbase="$old"
                return "$hit"
                ;;
            cd) return 1 ;;
        esac
        shift
    done
    [ "$#" -gt 1 ] || return 1
    shift
    while [ "$#" -gt 0 ]; do
        case "$1" in
            -C | --C) [ "$#" -gt 1 ] || return 1; base="$base/$2"; shift ;;
            -C=* | --C=*) base="$base/${1#*=}" ;;
            -o | --o) out="${2-}"; [ "$#" -gt 1 ] && shift ;;
            -o=* | --o=*) out="${1#*=}" ;;
            -p | -tags | -ldflags | -gcflags | -asmflags | -gccgoflags | -mod | -modfile | -overlay | -pgo | -pkgdir | -toolexec | -buildmode | -compiler | -installsuffix | -covermode | -coverpkg | -exec)
                [ "$#" -gt 1 ] && shift ;;
            -*) ;;
            *)
                if [ -z "$sub" ]; then
                    case "$1" in build | install | run) sub="$1" ;; *) return 1 ;; esac
                else
                    pkgs+=("$1")
                    [ "$sub" = run ] && break
                fi
                ;;
        esac
        shift
    done
    [ -n "$sub" ] && [ "$out" != /dev/null ] || return 1
    [ "${#pkgs[@]}" -gt 0 ] || pkgs=(.)
    [ "$sub" = build ] && [ -z "$out" ] && [ "${#pkgs[@]}" -gt 1 ] && [ "${pkgs[0]%.go}" = "${pkgs[0]}" ] && return 1
    for pkg in "${pkgs[@]}"; do
        case "$pkg" in *.go) case "$pkg" in */*) pkg="${pkg%/*}" ;; *) pkg=. ;; esac ;; esac
        case "$pkg" in
            github.com/Eden-Sun/agents-manager/godaemon*) pkg="$(norm_dir "${pkg#github.com/Eden-Sun/agents-manager/godaemon}")" ;;
            all) pkg=... ;;
            *) pkg="$(norm_dir "$base/$pkg")" ;;
        esac
        case "$pkg" in
            "$target" | "$target/...") return 0 ;;
            *...*)
                [ "$sub" = build ] && [ -z "$out" ] && continue
                # shellcheck disable=SC2254
                case "$target" in ${pkg//.../*}) return 0 ;; esac
                ;;
        esac
    done
    return 1
}

webbin=
if builds_web "$@"; then webbin=1; fi

owner="${AM_AGENT_NAME:-${USER:-$(id -un)}}"
owner="${owner//[^A-Za-z0-9._-]/_}"
hash="$(printf '%s' "$ROOT" | { sha256sum 2>/dev/null || shasum -a 256; } | cut -c1-12)"
dir="agm-ci/${owner}-${hash}"

if [ "$mode" = run ] || [ "$mode" = sync ]; then
    if [ "$remote_zstd" = yes ] && command -v zstd >/dev/null 2>&1; then
        pack=(zstd -1 -T0 -q) unpack="zstd -dqc"
    else
        pack=(gzip -1) unpack="gzip -dc"
    fi
    (
        cd "$ROOT"
        {
            git ls-files -co --exclude-standard -z || exit
            if [ -n "$webbin" ] && [ -d "$dist" ]; then find "$dist" -type f ! -name .gitkeep -print0; fi
        } |
            while IFS= read -r -d '' f; do
                case "$f" in
                    godaemon/*) ;;
                    *.png | *.jpg | *.jpeg | *.gif | *.webp | *.ico | *.icns | *.pdf | *.mp4 | *.woff | *.woff2 | *.ttf) continue ;;
                esac
                if [ -e "$f" ] || [ -L "$f" ]; then printf '%s\0' "$f"; fi
            done |
            tar --null -T - -cf - | "${pack[@]}"
    ) | rssh "mkdir -p ~/agm-ci && find ~/agm-ci -mindepth 1 -maxdepth 1 -type d -mmin +1440 ! -name '${owner}-${hash}' ! -name w -exec rm -rf {} + ; if command -v flock >/dev/null 2>&1; then exec 8>~/'${dir}.lock' && flock -w ${AGM_GO_REMOTE_LOCK_WAIT:-1800} 8 || { echo 'go-remote: 同一棵工作樹的遠端指令還在跑，等不到同步鎖' >&2; exit 1; }; fi; rm -rf ~/'${dir}' && mkdir -p ~/'${dir}' && ${unpack} | tar -xf - -C ~/'${dir}'" || {
        rc=$?
        echo "go-remote: 送檔到遠端 ~/${dir} 失敗（rc=${rc}）" >&2
        exit "$rc"
    }
fi
[ "$mode" = sync ] && exit 0

cmd="$(printf '%q ' "$@")"
rssh bash -s <<EOF
if command -v flock >/dev/null 2>&1 && [ -d ~/'${dir}' ]; then
    exec 218>~/'${dir}.lock' && flock -s -w ${AGM_GO_REMOTE_LOCK_WAIT:-1800} 218 || { echo "go-remote: 同一棵工作樹正在同步，等不到鎖" >&2; exit 1; }
fi
cd ~/'${dir}/godaemon' || { echo "go-remote: 遠端沒有 ~/${dir}（先不帶 --no-sync 同步一次）" >&2; exit 2; }
touch ~/'${dir}'
export PATH="\$HOME/.local/go/bin:\$HOME/go/bin:\$PATH"
if command -v flock >/dev/null 2>&1 && mkdir -p ~/agm-ci/w; then
    for k in \$(seq 1 ${AGM_GO_REMOTE_SLOTS:-12}); do
        exec 217>~/agm-ci/w/\$k.lock || continue
        if flock -n 217; then
            ln -sfn ~/'${dir}' ~/agm-ci/w/\$k.d && cd ~/agm-ci/w/\$k.d/godaemon && break
            flock -u 217
        fi
        exec 217>&-
    done
fi
if [ -n '${webbin}' ] && [ ! -f internal/webui/dist/index.html ]; then
    echo "go-remote: 警告：遠端的 ${dist} 沒有 index.html，編出的 agents-managerd-go 沒有網頁，開首頁會回 503。先 bun run build，再把 web/dist 複製到 ${dist}，不要帶 --no-sync 重編" >&2
fi
exec ${cmd} </dev/null
EOF
