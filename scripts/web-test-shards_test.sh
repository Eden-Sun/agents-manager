#!/usr/bin/env bash
set -u
here="$(cd "$(dirname "$0")" && pwd)"
. "$here/ops/ops-test-guard.sh"
ops_test_guard
script="$here/web-test-shards.sh"

unset AGM_BUN_CAPPED AGM_BUN_SCOPED AGM_BUN_CAP_MARK
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
mkdir -p "$tmp/bin"

cat > "$tmp/bin/bun" <<'MOCK'
#!/usr/bin/env bash
set -u
# 每次呼叫的 argv 逐一記一行（[] 包起來），斷言參數精確，不靠計數。
printf '[%s]\n' "$@" >> "$MOCK_DIR/argv.log"
shard=""
for a in "$@"; do
    case "$a" in --shard=*) shard="${a#--shard=}" ;; esac
done
i="${shard%%/*}"
calls="$MOCK_DIR/calls-$i"
attempt=$(( $(cat "$calls" 2>/dev/null || echo 0) + 1 ))
echo "$attempt" > "$calls"
rc=0
echo "$$" >> "$MOCK_DIR/pids"
grow() { exec perl -e 'my $x = "a" x (200 * 1024 * 1024); sleep 30'; }
case "$MOCK_MODE" in
    allgreen) ;;
    initfail) [ "$i" = 1 ] && [ "$attempt" = 1 ] && rc=1 ;;
    persistent) [ "$i" = 1 ] && rc=1 ;;
    grow) [ "$i" != 2 ] || grow ;;
    growretry) if [ "$i" = 1 ]; then [ "$attempt" = 1 ] && rc=1 || grow; fi ;;
    growsingle) grow ;;
    *) echo "unknown MOCK_MODE" >&2; exit 2 ;;
esac
echo "(mock) shard $i attempt $attempt"
if [ "$rc" -ne 0 ]; then
    echo "(fail) mock shard $i [12.50ms]"
fi
echo "Ran 2 tests across 1 files."
exit "$rc"
MOCK
chmod +x "$tmp/bin/bun"

run() {
    local mode="$1" name="$2"
    export MOCK_MODE="$mode" MOCK_DIR="$tmp/$name"
    mkdir -p "$MOCK_DIR"
    env -u WEB_FLAKE_FAIL_AFTER ${FLAKE_FAIL_AFTER:+WEB_FLAKE_FAIL_AFTER="$FLAKE_FAIL_AFTER"} PATH="$tmp/bin:$PATH" CHECK_WEB_SHARDS=2 WEB_FLAKE_LOG="$tmp/flakes.tsv" bash "$script" > "$tmp/$name.out" 2> "$tmp/$name.err"
    echo "$?" > "$tmp/$name.rc"
}

failures=0
expect() {
    if [ "$2" != 0 ]; then
        echo "FAIL: $1" >&2
        failures=$((failures + 1))
    else
        echo "ok: $1"
    fi
}
calls_of() { cat "$tmp/$1/calls-$2" 2>/dev/null || echo 0; }
argv_exact() {
    local log="$tmp/$1/argv.log"
    grep -qxF '[--shard=1/2]' "$log" && grep -qxF '[--shard=2/2]' "$log" \
        && [ -z "$(grep -vxE '\[test\]|\[--shard=[12]/2\]' "$log")" ]
}

run allgreen allgreen
expect "all-green rc=0" "$([ "$(cat "$tmp/allgreen.rc")" = 0 ] && echo 0 || echo 1)"
expect "all-green 不印重跑訊息" "$(grep -q '單獨重跑' "$tmp/allgreen.out" && echo 1 || echo 0)"
expect "all-green 不印 !! 警示" "$([ -s "$tmp/allgreen.err" ] && echo 1 || echo 0)"
expect "all-green 兩個 shard 各跑一次" "$([ "$(calls_of allgreen 1)" = 1 ] && [ "$(calls_of allgreen 2)" = 1 ] && echo 0 || echo 1)"
expect "all-green 彙總行 2 個 shard、4 條" "$(grep -q '==> bun test：2 個 shard，共 4 條、2 檔' "$tmp/allgreen.out" && echo 0 || echo 1)"
expect "all-green bun argv 精確 --shard=i/2" "$(argv_exact allgreen && echo 0 || echo 1)"

run initfail initfail
expect "initial-fail rc=0" "$([ "$(cat "$tmp/initfail.rc")" = 0 ] && echo 0 || echo 1)"
expect "initial-fail 印單獨重跑" "$(grep -q 'shard 1/2 第一次紅，單獨重跑' "$tmp/initfail.out" && echo 0 || echo 1)"
expect "initial-fail stderr 點名 shard 1" "$(grep -q '!! shard 1 平行跑時紅、單獨重跑綠' "$tmp/initfail.err" && echo 0 || echo 1)"
expect "initial-fail shard 1 跑兩次、shard 2 跑一次" "$([ "$(calls_of initfail 1)" = 2 ] && [ "$(calls_of initfail 2)" = 1 ] && echo 0 || echo 1)"
expect "initial-fail 重跑的 bun argv 仍精確 --shard=1/2" "$(grep -cxF '[--shard=1/2]' "$tmp/initfail/argv.log" | grep -qx 2 && argv_exact initfail && echo 0 || echo 1)"

expect "initial-fail 彙總不把重跑那次重複算進去" "$(grep -q '==> bun test：2 個 shard，共 4 條、2 檔' "$tmp/initfail.out" && echo 0 || echo 1)"
expect "initial-fail flake 紀錄一行：shard 與測試名（不含耗時）" "$([ "$(wc -l < "$tmp/flakes.tsv" | tr -d ' ')" = 1 ] && [ "$(cut -f3,4 "$tmp/flakes.tsv")" = "$(printf '1/2\tmock shard 1')" ] && echo 0 || echo 1)"
expect "initial-fail stderr 點名 flake 的測試與第幾次" "$(grep -q '!! flake：mock shard 1（shard 1/2；近 7 天第 1 次' "$tmp/initfail.err" && echo 0 || echo 1)"

run initfail initfail2
expect "同一條再 flake：第二次仍 rc=0，次數累計到 2" "$([ "$(cat "$tmp/initfail2.rc")" = 0 ] && grep -q '近 7 天第 2 次' "$tmp/initfail2.err" && echo 0 || echo 1)"
run initfail initfail3
expect "預設（3）：第三次 flake 轉紅並點名" "$([ "$(cat "$tmp/initfail3.rc")" = 1 ] && grep -q '已 flake 滿 3 次，不再當成綠燈：mock shard 1' "$tmp/initfail3.err" && ! grep -q '重跑仍紅' "$tmp/initfail3.err" && echo 0 || echo 1)"
FLAKE_FAIL_AFTER=0 run initfail initfail0
expect "WEB_FLAKE_FAIL_AFTER=0：關掉轉紅，第四次仍 rc=0" "$([ "$(cat "$tmp/initfail0.rc")" = 0 ] && grep -q '近 7 天第 4 次' "$tmp/initfail0.err" && echo 0 || echo 1)"
printf '%s\t%s\t1/2\tmock shard 1\n' "$(( $(date +%s) - 30 * 86400 ))" old > "$tmp/flakes.tsv"
FLAKE_FAIL_AFTER=2 run initfail initfail4
expect "超過 7 天的舊紀錄不算次數" "$([ "$(cat "$tmp/initfail4.rc")" = 0 ] && grep -q '近 7 天第 1 次' "$tmp/initfail4.err" && echo 0 || echo 1)"
rm -f "$tmp/flakes.tsv"

run persistent persistent
expect "persistent-fail rc=1" "$([ "$(cat "$tmp/persistent.rc")" = 1 ] && echo 0 || echo 1)"
expect "persistent-fail stderr 點名仍紅 shard" "$(grep -q '重跑仍紅的 shard：1' "$tmp/persistent.err" && echo 0 || echo 1)"
expect "persistent-fail shard 1 跑兩次" "$([ "$(calls_of persistent 1)" = 2 ] && echo 0 || echo 1)"
expect "persistent-fail 不寫 flake 紀錄（那是真的紅）" "$([ ! -e "$tmp/flakes.tsv" ] && echo 0 || echo 1)"
expect "persistent-fail bun argv 精確 --shard=i/2" "$(argv_exact persistent && echo 0 || echo 1)"

dead() {
    local p
    for p in $(cat "$tmp/$1/pids"); do
        kill -0 "$p" 2>/dev/null && return 1
    done
    return 0
}

start=$SECONDS
WEB_TEST_MEM_CAP_MB=100 run grow grow
expect "over-cap rc=1 且很快" "$([ "$(cat "$tmp/grow.rc")" = 1 ] && [ $((SECONDS - start)) -lt 20 ] && echo 0 || echo 1)"
expect "over-cap stderr 點名 shard 2/2 與上限" "$(grep -q '!! shard 2/2 killed: over the 100 MB cap' "$tmp/grow.err" && echo 0 || echo 1)"
expect "over-cap 不重跑，另一個 shard 跑完" "$([ "$(calls_of grow 2)" = 1 ] && [ "$(calls_of grow 1)" = 1 ] && ! grep -q '單獨重跑' "$tmp/grow.out" && grep -q '(mock) shard 1' "$tmp/grow.out" && echo 0 || echo 1)"
expect "over-cap 不寫 flake 紀錄、不留行程" "$([ ! -e "$tmp/flakes.tsv" ] && dead grow && echo 0 || echo 1)"

WEB_TEST_MEM_CAP_MB=100 run growretry growretry
expect "重跑那次也有上限" "$([ "$(cat "$tmp/growretry.rc")" = 1 ] && grep -q '!! shard 1/2 killed' "$tmp/growretry.err" && dead growretry && [ ! -e "$tmp/flakes.tsv" ] && echo 0 || echo 1)"

export MOCK_MODE=growsingle MOCK_DIR="$tmp/single"
mkdir -p "$MOCK_DIR"
CHECK_WEB_SHARDS=1 WEB_TEST_MEM_CAP_MB=100 PATH="$tmp/bin:$PATH" bash "$script" >"$tmp/single.out" 2>&1
rc=$?
expect "單程序模式也有上限" "$([ "$rc" != 0 ] && grep -q 'bun test used more than 100 MB' "$tmp/single.out" && dead single && echo 0 || echo 1)"

if [ "$failures" -ne 0 ]; then
    echo "web-test-shards_test: $failures 條失敗" >&2
    exit 1
fi
echo "web-test-shards_test: 全部通過"
