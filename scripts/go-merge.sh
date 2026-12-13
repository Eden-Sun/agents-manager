#!/usr/bin/env bash
set -euo pipefail

usage() {
    cat >&2 <<'EOF'
用法：scripts/go-merge.sh <分支>
      scripts/go-merge.sh --stage [基底] <分支>
      scripts/go-merge.sh --main [--checked] <分支>
  全程在暫時的 worktree 做，不碰主樹、不 force push；可以多人同時跑。
  預設         把 origin/<分支> 併進最新的 origin/go/stage1（merge commit），遠端 gofmt 乾淨、go build ./... 編得過就推；不跑測試
  --stage      同預設，可另外指定基底（不可以是 main）；只給一個名字時那是分支
  --main       把 origin/<分支> 接到最新 origin/main，跑 scripts/ci-rules_test.sh 與遠端 Go 全套（gofmt、build、vet、test -race），綠了直接推上 origin/main
  --checked    只能和 --main 一起用：改動含 Rust、web、ops 檔時必帶，表示已經另外跑過 scripts/check.sh changed 且是綠的
遠端建置機的設定與 scripts/go-remote.sh 相同：AGM_GO_REMOTE、AGM_GO_REMOTE_SSH_OPTS，或 ${AGM_GO_REMOTE_ENV:-~/.config/agents-manager/go-remote.env}。
結束碼：0 已推上（或本來就在目標裡）；2 用法或設定錯誤；3 衝突；4 檢查失敗；5 推不上去；6 含 Rust、web、ops 檔卻沒帶 --checked；75 遠端建置機不可用。
EOF
}

say() { printf 'go-merge: %s\n' "$*"; }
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

rssh() { ssh -o BatchMode=yes -o ConnectTimeout=10 -o ServerAliveInterval=30 ${ssh_opts[@]+"${ssh_opts[@]}"} "$remote" "$@"; }

fetch_target() {
    git fetch -q --no-tags --refmap= origin "+refs/heads/${target}:refs/worktree/target" || die 1 "抓不到 origin/${target}"
    base="$(git rev-parse refs/worktree/target)"
}

ci_rule_clashes() {
    git show "$1:scripts/ci-rules.tsv" | awk -F'|' '/^#/ || !NF { next } ($1 in seen) && seen[$1] != $0 { print $1 } { seen[$1] = $0 }' | sort -u
}

stop_on_conflict() {
    local kind="$1" files
    files="$(git -c core.quotePath=false diff --name-only --diff-filter=U)"
    if [ -z "$files" ]; then
        cat "$tmp/git.log" >&2
        die 1 "${kind} 失敗，但不是衝突"
    fi
    printf '%s\n' "$files" >&2
    git "$kind" --abort
    die 3 "以上檔案衝突，沒有推任何東西；請自己把分支接到最新 origin/${target}、解完再重跑"
}

rebase_branch() {
    local clashes
    git checkout -qf --detach "$tip"
    git -c core.attributesFile="$tmp/attributes" -c rerere.enabled=false -c rebase.autoStash=false \
        rebase --no-update-refs "$base" >"$tmp/git.log" 2>&1 || stop_on_conflict rebase
    head="$(git rev-parse HEAD)"
    clashes="$(comm -13 <(ci_rule_clashes "$base") <(ci_rule_clashes "$head"))"
    if [ -n "$clashes" ]; then
        printf 'scripts/ci-rules.tsv：%s\n' "$clashes" >&2
        die 3 "ci-rules.tsv 同一個樣式有兩列不同內容，只有第一列會生效；請在分支上併成一列再重跑"
    fi
}

merge_branch() {
    git checkout -qf --detach "$base"
    git -c core.attributesFile="$tmp/attributes" -c rerere.enabled=false \
        merge -q --no-ff --no-edit -m "merge: ${branch} 進 ${target}" "$tip" >"$tmp/git.log" 2>&1 || stop_on_conflict merge
    head="$(git rev-parse HEAD)"
}

changed_files() { git -c core.quotePath=false diff --name-only --no-renames "$1" "$2"; }

refuse_unchecked() {
    local f parts hit=""
    while IFS= read -r f; do
        case "$f" in
            '' | scripts/ci-rules.tsv | scripts/ci-rules-golden.tsv | godaemon/contract/fixtures/p3_pending*) continue ;;
        esac
        parts="$(printf '%s\n' "$f" | bash scripts/ci-changed-parts.sh)" || die 1 "scripts/ci-changed-parts.sh 失敗"
        case "$parts" in
            '' | go) ;;
            *) hit="${hit}${f}"$'\n' ;;
        esac
    done <<<"$(changed_files "$base" "$head")"
    [ -n "$hit" ] || return 0
    printf '%s' "$hit" >&2
    die 6 "以上檔案屬於 Rust、web、ops 的檢查範圍，這支腳本不會驗；請先在分支上跑 scripts/check.sh changed，綠了再加 --checked 重跑"
}

remote_script() {
    cat <<'EOF'
set -euo pipefail
mode="$1"
shift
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
[ "$mode" != stage ] || exit 0
[ -f "$work/scripts/race-shards.sh" ] || { echo "go-merge: 缺 scripts/race-shards.sh，拒絕以未分片的方式跑 go test" >&2; exit 1; }
. "$work/scripts/race-shards.sh"
gorun() { "$@"; }
echo "==> go vet ./..."
go vet ./...
if [ "$#" -gt 0 ]; then
    echo "==> go test -race -count=1 $*"
    run_go_race_tests "$@"
else
    echo "==> 沒有受影響的套件，略過 go test"
fi
EOF
}

remote_checks() {
    local rc=0 args="" script
    [ "$#" -eq 0 ] || args="$(printf ' %q' "$@")"
    git archive --format=tar.gz -o "$tmp/src.tar.gz" "$head" -- . ':(exclude)docs/screenshots'
    script="$(remote_script)"
    rssh "bash -c '${script}' go-merge ${mode}${args}" <"$tmp/src.tar.gz" || rc=$?
    case "$rc" in
        0) ;;
        74 | 255) die 75 "遠端建置機中途不可用（rc=${rc}），檢查沒有跑完，沒有推任何東西" ;;
        *) die 4 "Go 檢查失敗（rc=${rc}），沒有推任何東西" ;;
    esac
}

main() {
    local checked=0 to_main=0 to_stage=0 after_stage="" conf d pkgs list tested tries=0 max=5
    mode=stage target=go/stage1 branch=""
    while [ "$#" -gt 0 ]; do
        case "$1" in
            --checked) checked=1 ;;
            --main) to_main=1 ;;
            --stage)
                to_stage=1
                case "${2:-}" in
                    '' | -*) ;;
                    *)
                        after_stage="$2"
                        shift
                        ;;
                esac
                ;;
            -h | --help) usage; exit 0 ;;
            -*) usage; exit 2 ;;
            *)
                [ -z "$branch" ] || { usage; exit 2; }
                branch="$1"
                ;;
        esac
        shift
    done
    if [ -z "$branch" ]; then
        branch="$after_stage"
    elif [ -n "$after_stage" ]; then
        target="$after_stage"
    fi
    [ -n "$branch" ] || { usage; exit 2; }
    if [ "$to_main" = 1 ]; then
        [ "$to_stage" = 0 ] || die 2 "--main 和 --stage 不能一起用"
        mode=full target=main max=3
    elif [ "$checked" = 1 ]; then
        die 2 "--checked 只能和 --main 一起用"
    fi
    git check-ref-format "refs/heads/$branch" && [ "$branch" != main ] || die 2 "分支名不能用：${branch}"
    git check-ref-format "refs/heads/$target" && [ "$target" != "$branch" ] || die 2 "基底名不能用：${target}"
    [ "$mode" != stage ] || [ "$target" != main ] || die 2 "這個模式不跑測試，不可以推 main；要推 main 請用 --main"

    ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
    conf="${AGM_GO_REMOTE_ENV:-$HOME/.config/agents-manager/go-remote.env}"
    if [ -f "$conf" ]; then
        # shellcheck disable=SC1090
        . "$conf"
    fi
    remote="${AGM_GO_REMOTE:-}"
    [ -n "$remote" ] || die 2 "未設定 AGM_GO_REMOTE（user@host），也沒有 ${conf}"
    read -r -a ssh_opts <<<"${AGM_GO_REMOTE_SSH_OPTS:-}"
    for d in "$HOME/.local/go/bin" "$HOME/go/bin"; do
        [ -d "$d" ] && PATH="$d:$PATH"
    done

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
    tested=""

    while :; do
        if [ "$mode" = stage ]; then
            head="$tip"
            git merge-base --is-ancestor "$tip" "$base" || merge_branch
        else
            rebase_branch
        fi
        if git merge-base --is-ancestor "$head" "$base"; then
            say "${branch} 的改動已經在 origin/${target}，沒有東西要推"
            exit 0
        fi
        say "${branch}（${tip:0:9}）接到 origin/${target} ${base:0:9} → ${head:0:9}"
        list=()
        if [ "$mode" = full ]; then
            [ "$checked" = 1 ] || refuse_unchecked
            bash scripts/ci-rules_test.sh || die 4 "scripts/ci-rules_test.sh 失敗，沒有推任何東西"
            pkgs=./...
            if [ -n "$tested" ]; then
                changed_files "$tested" "$head" >"$tmp/changed"
                pkgs="$(bash scripts/check-go-affected.sh <"$tmp/changed")" || pkgs=./...
            else
                timeout 20 ssh -o BatchMode=yes -o ConnectTimeout=10 ${ssh_opts[@]+"${ssh_opts[@]}"} "$remote" true </dev/null ||
                    die 75 "遠端建置機連不上，沒有推任何東西"
            fi
            while IFS= read -r d; do
                [ -z "$d" ] || list+=("$d")
            done <<<"$pkgs"
        fi
        remote_checks ${list[@]+"${list[@]}"}
        tested="$head"

        if git push -q origin "${head}:refs/heads/${target}"; then
            say "已推上 origin/${target}：${head}"
            exit 0
        fi
        d="$base"
        fetch_target
        if git merge-base --is-ancestor "$head" "$base"; then
            say "已推上 origin/${target}：${head}"
            exit 0
        fi
        [ "$base" != "$d" ] || die 5 "推不上 origin/${target}，而且它沒有變（權限或網路問題，見上方 git 訊息）"
        tries=$((tries + 1))
        [ "$tries" -le "$max" ] || die 5 "重接 ${max} 次仍被別人先推，沒有推任何東西；稍後再跑一次"
        say "別人先推了 origin/${target}，重接重跑（第 ${tries}/${max} 次）"
    done
}

main "$@"
exit
