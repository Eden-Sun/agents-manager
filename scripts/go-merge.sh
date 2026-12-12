#!/usr/bin/env bash
set -euo pipefail

usage() {
    cat >&2 <<'EOF'
用法：scripts/go-merge.sh <分支> [目標，預設 go/stage1]
  把 origin/<分支> 併進最新的 origin/<目標>，遠端 gofmt 乾淨、go build ./... 編得過就推；不跑測試。
  全程在暫時的 worktree 做，不碰主樹、不 force push；撞到別人先推會自動重併重編再推。目標不可以是 main。
遠端建置機的設定與 scripts/go-remote.sh 相同：AGM_GO_REMOTE、AGM_GO_REMOTE_SSH_OPTS，或 ${AGM_GO_REMOTE_ENV:-~/.config/agents-manager/go-remote.env}。
結束碼：0 已推上（或本來就在目標裡）；2 用法或設定錯誤；3 衝突；4 gofmt 或 build 失敗；5 推不上去；75 遠端建置機不可用。
EOF
}

die() {
    local rc="$1"
    shift
    printf 'go-merge: %s\n' "$*" >&2
    exit "$rc"
}

cleanup() {
    cd /
    git -C "$ROOT" worktree remove --force "$wt" >/dev/null 2>&1 || true
    /bin/rm -rf "${tmp:?}"
}

fetch_target() {
    git fetch -q --no-tags --refmap= origin "+refs/heads/${target}:refs/worktree/target" || die 2 "抓不到 origin/${target}"
    base="$(git rev-parse refs/worktree/target)"
}

merge_branch() {
    local files
    git checkout -qf --detach "$base"
    if ! git -c core.attributesFile="$tmp/attributes" -c rerere.enabled=false \
        merge -q --no-ff --no-edit -m "merge: ${branch} 進 ${target}" "$tip" >"$tmp/merge.log" 2>&1; then
        files="$(git -c core.quotePath=false diff --name-only --diff-filter=U)"
        if [ -z "$files" ]; then
            cat "$tmp/merge.log" >&2
            die 1 "merge 失敗，但不是衝突"
        fi
        printf '%s\n' "$files" >&2
        git merge --abort
        die 3 "以上檔案衝突，沒有推任何東西；請在分支上併入最新 origin/${target}、解完再重跑"
    fi
    head="$(git rev-parse HEAD)"
}

remote_script() {
    cat <<'EOF'
set -euo pipefail
root="$HOME/agm-merge"
mkdir -p "$root/w"
find "$root" -mindepth 1 -maxdepth 1 -type d -name "run.*" -mmin +1440 -exec rm -rf {} + 2>/dev/null || true
dir="$(mktemp -d "$root/run.XXXXXX")"
link=""
trap "exit 129" HUP
trap "exit 130" INT
trap "exit 143" TERM
trap "cd /; [ -z \"\$link\" ] || rm -f \"\$link\"; rm -rf \"\$dir\"" EXIT
tar -xzf - -C "$dir" || { echo "go-merge: 遠端解檔失敗" >&2; exit 74; }
exec </dev/null
work="$dir"
if command -v flock >/dev/null 2>&1; then
    for k in 1 2 3 4 5 6 7 8; do
        exec 217>"$root/w/$k.lock"
        if flock -n 217; then
            link="$root/w/$k.d"
            ln -sfn "$dir" "$link"
            work="$link"
            break
        fi
        exec 217>&-
    done
fi
cd "$work/godaemon"
export PATH="$HOME/.local/go/bin:$HOME/go/bin:$PATH"
echo "==> gofmt -l ."
bad="$(gofmt -l .)"
if [ -n "$bad" ]; then
    printf "%s\n" "$bad" >&2
    echo "go-merge: 以上檔案未 gofmt" >&2
    exit 1
fi
echo "==> go build ./..."
go build ./...
EOF
}

remote_build() {
    local rc=0 script
    git archive --format=tar.gz -o "$tmp/src.tar.gz" "$head" -- . ':(exclude)docs/screenshots'
    script="$(remote_script)"
    ssh -o BatchMode=yes -o ConnectTimeout=10 -o ServerAliveInterval=30 ${ssh_opts[@]+"${ssh_opts[@]}"} "$remote" \
        "bash -c '${script}' go-merge" <"$tmp/src.tar.gz" || rc=$?
    case "$rc" in
        0) ;;
        74 | 255) die 75 "遠端建置機不可用（rc=${rc}），沒有推任何東西" ;;
        *) die 4 "gofmt 或 go build 失敗（rc=${rc}），沒有推任何東西" ;;
    esac
}

main() {
    local conf old tries=0
    case "${1:-}" in -h | --help) usage; exit 0 ;; -*) usage; exit 2 ;; esac
    [ "$#" -ge 1 ] && [ "$#" -le 2 ] || { usage; exit 2; }
    branch="$1" target="${2:-go/stage1}"
    git check-ref-format "refs/heads/$branch" || die 2 "分支名不能用：${branch}"
    git check-ref-format "refs/heads/$target" || die 2 "目標名不能用：${target}"
    [ "$target" != main ] || die 2 "這支腳本不跑測試，不可以推 main"
    [ "$target" != "$branch" ] || die 2 "分支和目標相同：${branch}"

    ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
    conf="${AGM_GO_REMOTE_ENV:-$HOME/.config/agents-manager/go-remote.env}"
    if [ -f "$conf" ]; then
        # shellcheck disable=SC1090
        . "$conf"
    fi
    remote="${AGM_GO_REMOTE:-}"
    [ -n "$remote" ] || die 2 "未設定 AGM_GO_REMOTE（user@host），也沒有 ${conf}"
    read -r -a ssh_opts <<<"${AGM_GO_REMOTE_SSH_OPTS:-}"

    tmp="$(mktemp -d "${TMPDIR:-/tmp}/go-merge.XXXXXX")"
    wt="$tmp/$(basename "$tmp")"
    trap cleanup EXIT
    trap 'exit 129' HUP
    trap 'exit 130' INT
    trap 'exit 143' TERM
    printf '%s\n' 'docs/GO-DAEMON.md merge=union' 'scripts/ci-rules.tsv merge=union' >"$tmp/attributes"
    git -C "$ROOT" worktree add -q --no-checkout --detach "$wt"
    cd "$wt"
    git fetch -q --no-tags --refmap= origin "+refs/heads/${branch}:refs/worktree/branch" || die 2 "origin 沒有分支 ${branch}（要先推上去）"
    tip="$(git rev-parse refs/worktree/branch)"
    fetch_target

    while :; do
        if git merge-base --is-ancestor "$tip" "$base"; then
            echo "go-merge: ${branch} 已經在 origin/${target}"
            exit 0
        fi
        merge_branch
        echo "go-merge: ${branch}（${tip:0:9}）併進 ${target}（${base:0:9}）→ ${head:0:9}"
        remote_build
        if git push -q origin "${head}:refs/heads/${target}"; then
            echo "go-merge: 已推上 origin/${target}：${head}"
            exit 0
        fi
        old="$base"
        fetch_target
        [ "$base" != "$old" ] || die 5 "推不上 origin/${target}，而且目標沒有變（權限或網路問題，見上方 git 訊息）"
        tries=$((tries + 1))
        [ "$tries" -le 10 ] || die 5 "重試 10 次仍被別人先推，沒有推任何東西；稍後再跑一次"
        echo "go-merge: 別人先推了 ${target}，重併重編（第 ${tries}/10 次）"
    done
}

main "$@"
exit
