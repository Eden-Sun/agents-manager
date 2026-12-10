#!/usr/bin/env bash
set -euo pipefail

usage() {
    cat >&2 <<'EOF'
用法：scripts/go-mutation.sh [選項] [<git ref 範圍 A..B> | <檔案…>]
  對改到的 godaemon 非測試 .go 檔做變異測試（只變異這些檔，跑它們所在套件的 go test），列出存活的變異與存活率。
  不給範圍或檔案：相對 origin/main（merge-base）改到的檔，含未提交與未追蹤；給 ref 範圍或不給時只變異改到的行（未追蹤的檔整檔），直接給檔案就整檔。
  總時間有限，依序先跑守門刪除、條件反轉、比較運算子，再跑邊界、布林、字串、整數 ±1。
  變異：條件反轉、邊界（< ↔ <= 等）、整數常數 ±1、比較／邏輯運算子、刪除 return 前的 if 守門、布林常數、字串常數。
選項：
  --sql          連 SQL 字串也變異（預設跳過含 SELECT／INSERT／UPDATE… 的字串）
  --race         go test 加 -race（預設不加）
  --timeout 秒   每個變異的測試逾時（預設 60）
  --budget 分    總時間上限，超過就輸出已跑的部分（預設 20）
  --jobs N       同時跑幾個變異（預設 2）
  --wait 秒      等建置機變異鎖的上限（預設 600）
  --list         只列出會產生的變異，不跑測試
一律在遠端建置機跑（scripts/go-remote.sh），整台同時只有一個變異工作（flock），nice 19；
  建置機有 go 名額目錄（~/agm-ci/.slots）時整個工作只占一個 heavy 名額，各變異的 go test 不再各自排隊。
AGM_GO_MUTATION_LOCAL=1 改在本機跑：一樣 nice 19，本機同時也只准一個（另一把本機鎖）。
遠端用獨立的同步目錄（AGM_GO_REMOTE_JOB），不會跟同一棵工作樹的 check.sh 互相清檔，結束就刪。
結束碼：0 沒有存活；1 有存活；2 錯誤（含未變異時測試就失敗）；4 總時間用完、沒跑完且已跑的都被殺掉；75 鎖等不到或建置機連不上。
EOF
}

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"

take_slot() {
    local slots="${AGM_GO_MUTATION_SLOTS_DIR:-$HOME/agm-ci/.slots}"
    [ -d "$slots" ] && [ -z "${AGM_GO_SLOT_HELD:-}" ] || return 0
    local n="${AGM_GO_MUTATION_SLOT_COUNT:-5}" end=$((SECONDS + $1)) i
    while :; do
        for i in $(seq 1 "$n"); do
            exec 8>"$slots/heavy.$i"
            if flock -n 8; then
                export AGM_GO_SLOT_HELD=1
                return 0
            fi
            exec 8>&-
        done
        if [ "$SECONDS" -ge "$end" ]; then
            echo "go-mutation: 建置機 heavy 名額等了 $1 秒仍是滿的" >&2
            exit 75
        fi
        sleep 2
    done
}

inner() {
    local wait=$1 d
    shift
    for d in "$HOME/go/bin" "$HOME/.local/go/bin"; do
        [ -d "$d" ] && PATH="$d:$PATH"
    done
    if ! command -v go >/dev/null 2>&1; then
        echo "go-mutation: 找不到 go" >&2
        exit 2
    fi
    local lock="${AGM_GO_MUTATION_LOCK:-$HOME/agm-ci/go-mutation.lock}" where=建置機
    if [ "${AGM_GO_MUTATION_LOCAL:-}" = 1 ]; then
        lock="${AGM_GO_MUTATION_LOCAL_LOCK:-$HOME/.cache/agents-manager/go-mutation-local.lock}" where=本機
        export AGM_GO_LOCAL=1
    fi
    mkdir -p "$(dirname "$lock")"
    exec 9>"$lock"
    if ! flock -w "$wait" 9; then
        echo "go-mutation: ${where}上已有變異工作在跑，等了 ${wait} 秒仍拿不到鎖" >&2
        exit 75
    fi
    take_slot "$wait"
    MUT_TMP="$(mktemp -d)"
    trap 'rm -rf "${MUT_TMP:?}"' EXIT
    (cd "$ROOT/scripts/gomutate" && GOFLAGS= go build -o "$MUT_TMP/gomutate" .)
    export GOMAXPROCS="${AGM_GO_MUTATION_PROCS:-4}"
    set +e
    nice -n 19 "$MUT_TMP/gomutate" "$@"
    local rc=$?
    set -e
    return "$rc"
}

if [ "${1:-}" = --inner ]; then
    shift
    wait=$1
    shift
    cd "$ROOT/godaemon"
    inner "$wait" "$@"
    exit $?
fi

changed_lines() {
    sed -n 's/^@@ -[0-9,]* +\([0-9]*\)\(,\([0-9]*\)\)\{0,1\} @@.*/\1 \3/p' |
        awk '{ n = ($2 == "") ? 1 : $2; if (n == 0) { a = $1; b = $1 + 1 } else { a = $1; b = $1 + n - 1 } printf "%s%d-%d", sep, a, b; sep = "," }'
}

flags=() wait=600 targets=()
while [ "$#" -gt 0 ]; do
    case "$1" in
        -h | --help) usage; exit 0 ;;
        --sql) flags+=(-sql); shift ;;
        --race) flags+=(-race); shift ;;
        --list) flags+=(-list); shift ;;
        --timeout) flags+=(-timeout "${2:?}s"); shift 2 ;;
        --budget) flags+=(-budget "${2:?}m"); shift 2 ;;
        --jobs) flags+=(-jobs "${2:?}"); shift 2 ;;
        --wait) wait="${2:?}"; shift 2 ;;
        --) shift; targets+=("$@"); break ;;
        -*) echo "go-mutation: 不認得的選項 $1" >&2; usage; exit 2 ;;
        *) targets+=("$1"); shift ;;
    esac
done

cd "$ROOT"
diffspec=()
if [ "${#targets[@]}" -eq 0 ]; then
    diffspec=("$(git merge-base origin/main HEAD)")
    list="$( { git diff --name-only --no-renames "${diffspec[@]}"; git ls-files --others --exclude-standard -- godaemon; } | sort -u)"
elif [ "${#targets[@]}" -eq 1 ] && [[ "${targets[0]}" == *..* ]]; then
    diffspec=("${targets[0]}")
    list="$(git diff --name-only --no-renames "${diffspec[@]}")"
else
    list="$(printf '%s\n' "${targets[@]}")"
fi

files=()
while IFS= read -r f; do
    [ -n "$f" ] || continue
    case "$f" in
        godaemon/*) ;;
        *) [ -f "godaemon/$f" ] && f="godaemon/$f" ;;
    esac
    case "$f" in
        godaemon/*_test.go) continue ;;
        godaemon/*.go) ;;
        *) continue ;;
    esac
    [ -f "$f" ] || continue
    spec=""
    if [ "${#diffspec[@]}" -gt 0 ] && git ls-files --error-unmatch -- "$f" >/dev/null 2>&1; then
        spec="$(git diff -U0 --no-renames "${diffspec[@]}" -- "$f" | changed_lines)"
        if [ -z "$spec" ]; then
            continue
        fi
        spec="@$spec"
    fi
    files+=("${f#godaemon/}$spec")
done <<<"$list"

if [ "${#files[@]}" -eq 0 ]; then
    echo "go-mutation: 沒有改到的 godaemon 非測試 .go 檔，不用跑"
    exit 0
fi
echo "go-mutation: 變異 ${#files[@]} 個檔：${files[*]}" >&2

if [ "${AGM_GO_MUTATION_LOCAL:-}" = 1 ]; then
    cd "$ROOT/godaemon"
    inner "$wait" "${flags[@]}" "${files[@]}"
    exit $?
fi
AGM_GO_REMOTE_JOB="mutation-$$-${RANDOM}" exec "$ROOT/scripts/go-remote.sh" -- bash ../scripts/go-mutation.sh --inner "$wait" "${flags[@]}" "${files[@]}"
