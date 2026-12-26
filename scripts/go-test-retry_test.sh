#!/usr/bin/env bash
set -u
here="$(cd "$(dirname "$0")" && pwd)"
. "$here/ops/ops-test-guard.sh"
ops_test_guard

tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT

cat > "$tmp/run.sh" <<'RUN'
set -euo pipefail
. "$SCRIPTS/race-shards.sh"
gorun() { "$@"; }
go() {
    if [ "${!#}" = "./first" ]; then
        cat "$CASE/first.log"
        return "$(cat "$CASE/first.rc")"
    fi
    printf '%s\n' "$*" >> "$CASE/retries"
    cat "$CASE/retry.log"
    return "$(cat "$CASE/retry.rc")"
}
env() { while [[ "$1" == *=* ]]; do shift; done; "$@"; }
go_test_retrying go test ./first
RUN

failures=0
expect() {
    if [ "$2" != 0 ]; then
        echo "FAIL: $1" >&2
        cat "$CASE/out" >&2
        failures=$((failures + 1))
    else
        echo "ok: $1"
    fi
}
is() { [ "$1" = "$2" ] && echo 0 || echo 1; }

setup() {
    export CASE="$tmp/$1"
    mkdir -p "$CASE"
    : > "$CASE/retries"
    printf '%s\n' "$2" > "$CASE/first.log"
    echo 1 > "$CASE/first.rc"
    printf '%s\n' "${3:-}" > "$CASE/retry.log"
    echo "${4:-0}" > "$CASE/retry.rc"
}
run() {
    env -u WEB_FLAKE_FAIL_AFTER ${FLAKE_FAIL_AFTER:+WEB_FLAKE_FAIL_AFTER="$FLAKE_FAIL_AFTER"} \
        SCRIPTS="$here" WEB_FLAKE_LOG="${FLAKES:-$CASE/flakes.tsv}" bash "$tmp/run.sh" > "$CASE/out" 2>&1
    echo "$?" > "$CASE/rc"
}
rc() { cat "$CASE/rc"; }
retries() { grep -c . "$CASE/retries"; }

one=$'--- FAIL: TestA (1.00s)\n    a_test.go:1: boom\nFAIL\nFAIL\texample/p\t1.0s\nok  \texample/q\t1.0s\nFAIL'
passA=$'=== RUN   TestA\n--- PASS: TestA (0.10s)\nPASS\nok  \texample/p\t0.1s'

setup green "$one" "$passA"; run
expect "一條具名失敗、單獨重跑綠 → 綠" "$(is "$(rc)" 0)"
expect "重跑只帶那一條、那個套件、-race -count=1" "$(grep -qF 'test -race -count=1 -timeout 20m -v -run ^(TestA)$ example/p' "$CASE/retries" && echo 0 || echo 1)"
expect "印出重試了哪一條" "$(grep -q '重試.*example/p TestA' "$CASE/out" && echo 0 || echo 1)"
expect "記進 flake 紀錄" "$(grep -q $'\tgo\texample/p.TestA$' "$CASE/flakes.tsv" && echo 0 || echo 1)"

setup still "$one" $'--- FAIL: TestA (0.10s)\nFAIL' 1; run
expect "重跑仍紅 → 紅" "$(is "$(rc)" 1)"
expect "只重跑一次" "$(is "$(retries)" 1)"

setup skipped "$one" $'--- SKIP: TestA (0.00s)\nok  \texample/p\t0.1s'; run
expect "重跑沒有 PASS（skip／沒跑到）→ 紅" "$(is "$(rc)" 1)"

export FLAKES="$tmp/shared.tsv"
for i in 1 2 3; do setup "again$i" "$one" "$passA"; run; echo "$(rc)" >> "$tmp/again"; done
expect "同一條第三次 flake 轉紅" "$(is "$(paste -sd ' ' - < "$tmp/again")" "0 0 1")"
FLAKE_FAIL_AFTER=0
setup off "$one" "$passA"; run
expect "WEB_FLAKE_FAIL_AFTER=0 關掉轉紅" "$(is "$(rc)" 0)"
unset FLAKES FLAKE_FAIL_AFTER

never() {
    setup "$1" "$2" "$passA"; run
    expect "$1：不重試、紅" "$([ "$(rc)" = 1 ] && [ "$(retries)" = 0 ] && echo 0 || echo 1)"
}
never "DATA RACE" $'WARNING: DATA RACE\n'"$one"
never "panic" $'panic: boom\n'"$one"
never "逾時" $'panic: test timed out after 20m0s\n'"$one"
never "build error" $'# example/r\nFAIL\texample/r [build failed]\n'"$one"
never "沒有具名測試的套件失敗" $'exit status 1\nFAIL\texample/r\t0.1s\n'"$one"
never "名稱對不到套件" $'--- FAIL: TestA (1.00s)\nok  \texample/q\t1.0s'
never "不是測試失敗" 'go-shim: 等不到名額'
six=""
for i in 1 2 3 4 5 6; do six+="--- FAIL: Test$i (0.10s)"$'\n'; done
never "超過五條" "${six}"$'FAIL\nFAIL\texample/p\t1.0s'

exit "$([ "$failures" = 0 ] && echo 0 || echo 1)"
