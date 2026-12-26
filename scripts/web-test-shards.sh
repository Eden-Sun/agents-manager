#!/usr/bin/env bash
set -u
cap_script="$(cd "$(dirname "$0")/.." && pwd)/godaemon/internal/herdrshim/assets/bun.sh"
scripts_dir="$(cd "$(dirname "$0")" && pwd)"
cd "$(dirname "$0")/../web" || exit 1

n="${CHECK_WEB_SHARDS:-}"
if [ -z "$n" ]; then
    cores="$(nproc 2>/dev/null || sysctl -n hw.ncpu 2>/dev/null || echo 4)"
    n=$(( cores < 8 ? cores : 8 ))
fi
mem_cap_mb="${WEB_TEST_MEM_CAP_MB:-6144}"
bun_test=(bun test)
if [ -f "$cap_script" ]; then
    bun_test=(bash "$cap_script" test)
else
    echo "!! $cap_script is missing: bun test runs without a memory cap" >&2
fi
capped() {
    local mark="$1"
    shift
    AGM_BUN_CAP_MARK="$mark" "${bun_test[@]}" "$@"
}
over_cap() {
    printf '!! shard %s killed: over the %s MB cap; not retried (WEB_TEST_MEM_CAP_MB)\n' "$1" "$mem_cap_mb" >&2
}

if [ "$n" -le 1 ]; then
    exec "${bun_test[@]}" "$@"
fi

tmp="$(mktemp -d "${TMPDIR:-/tmp}/web-shards.XXXXXX")"
trap 'rm -rf "$tmp"' EXIT
pids=()
for i in $(seq 1 "$n"); do
    capped "$tmp/$i.mem" --shard="$i/$n" "$@" > "$tmp/$i.log" 2>&1 &
    pids+=($!)
done
rc=0
failed=()
retried=()
. "$scripts_dir/flake-record.sh"
note_flake() {
    local shard="$1" log="$2" names
    names="$(sed -n 's/^(fail) //p' "$log" | sed 's/ \[[0-9.]*m\{0,1\}s\]$//' | LC_ALL=C sort -u)"
    [ -n "$names" ] || names="(shard ${shard} 沒有印出失敗的測試名：逾時或整個程序掛掉)"
    flake_note "$shard" "shard $shard" "$names"
}
for i in $(seq 1 "$n"); do
    wait "${pids[$((i - 1))]}" || failed+=("$i")
done
for i in $(seq 1 "$n"); do
    printf '\n--- shard %s/%s ---\n' "$i" "$n"
    cat "$tmp/$i.log"
done
for i in ${failed[@]+"${failed[@]}"}; do
    if [ -s "$tmp/$i.mem" ]; then
        over_cap "$i/$n" "$tmp/$i.mem"
        rc=1
        continue
    fi
    printf '\n--- shard %s/%s 第一次紅，單獨重跑 ---\n' "$i" "$n"
    if capped "$tmp/$i.mem" --shard="$i/$n" "$@" > "$tmp/$i.retry.log" 2>&1; then
        tail -4 "$tmp/$i.retry.log"
        retried+=("$i")
        note_flake "$i/$n" "$tmp/$i.log"
    else
        cat "$tmp/$i.retry.log"
        [ ! -s "$tmp/$i.mem" ] || over_cap "$i/$n" "$tmp/$i.mem"
        rc=1
    fi
done
total="$(for i in $(seq 1 "$n"); do grep -h '^Ran ' "$tmp/$i.log"; done | awk '{t+=$2; f+=$5} END {printf "%d 條、%d 檔", t, f}')"
printf '\n==> bun test：%s 個 shard，共 %s\n' "$n" "$total"
if [ "${#retried[@]}" -gt 0 ]; then
    printf '!! shard %s 平行跑時紅、單獨重跑綠（多半是逾時或跨檔 timing）；連續出現就去找那個 shard 裡漏 async 的檔。\n' "${retried[*]}" >&2
fi
if [ "${#flaky[@]}" -gt 0 ]; then
    printf '!! 同一條測試近 %s 天已 flake 滿 %s 次，不再當成綠燈：%s\n' "$flake_days" "$flake_fail_after" "${flaky[*]}" >&2
    rc=1
fi
if [ "$rc" -ne 0 ] && [ "${#failed[@]}" -gt "${#retried[@]}" ]; then
    printf '!! 重跑仍紅的 shard：%s（往上找該段的 (fail)／error；要序列重跑同一組：bun test --shard=<i>/%s）\n' "${failed[*]}" "$n" >&2
fi
exit "$rc"
