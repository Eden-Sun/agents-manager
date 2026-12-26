#!/usr/bin/env bash
set -u
cd "$(dirname "$0")/../web" || exit 1

n="${CHECK_WEB_SHARDS:-}"
if [ -z "$n" ]; then
    cores="$(nproc 2>/dev/null || sysctl -n hw.ncpu 2>/dev/null || echo 4)"
    n=$(( cores < 8 ? cores : 8 ))
fi
mem_cap_mb="${WEB_TEST_MEM_CAP_MB:-6144}"
[ -n "$(ps -o rss= -p $$)" ] || echo "!! ps cannot read RSS here: the ${mem_cap_mb} MB memory cap is not enforced" >&2
capped() {
    local mark="$1" pid watcher rc
    shift
    "$@" &
    pid=$!
    trap 'kill "$pid" 2>/dev/null; exit 130' INT TERM
    (
        while sleep 2; do
            rss="$(ps -o rss= -p "$pid" | tr -d ' ')"
            [ -n "$rss" ] || exit 0
            if [ "$mem_cap_mb" -gt 0 ] && [ "$rss" -gt $((mem_cap_mb * 1024)) ]; then
                echo $((rss / 1024)) > "$mark"
                kill -KILL "$pid"
                exit 0
            fi
        done
    ) >/dev/null 2>&1 &
    watcher=$!
    wait "$pid"
    rc=$?
    kill "$watcher" 2>/dev/null
    wait "$watcher" 2>/dev/null
    trap - INT TERM
    return "$rc"
}
over_cap() {
    printf '!! shard %s killed: RSS %s MB is over the %s MB cap; not retried (WEB_TEST_MEM_CAP_MB)\n' "$1" "$(cat "$2")" "$mem_cap_mb" >&2
}

if [ "$n" -le 1 ]; then
    mark="$(mktemp "${TMPDIR:-/tmp}/web-mem.XXXXXX")" || exit 1
    trap 'rm -f "${mark:?}"' EXIT
    capped "$mark" bun test "$@"
    rc=$?
    [ ! -s "$mark" ] || over_cap 1/1 "$mark"
    exit "$rc"
fi

tmp="$(mktemp -d "${TMPDIR:-/tmp}/web-shards.XXXXXX")"
trap 'rm -rf "$tmp"' EXIT
pids=()
for i in $(seq 1 "$n"); do
    capped "$tmp/$i.mem" bun test --shard="$i/$n" "$@" > "$tmp/$i.log" 2>&1 &
    pids+=($!)
done
rc=0
failed=()
retried=()
flake_log="${WEB_FLAKE_LOG:-${XDG_CACHE_HOME:-$HOME/.cache}/agents-manager/web-flakes.tsv}"
flake_days="${WEB_FLAKE_WINDOW_DAYS:-7}"
flake_fail_after="${WEB_FLAKE_FAIL_AFTER:-3}"
flaky=()
note_flake() {
    local shard="$1" log="$2" now iso names name seen
    now="$(date +%s)"
    iso="$(date -u +%Y-%m-%dT%H:%M:%SZ)"
    names="$(sed -n 's/^(fail) //p' "$log" | sed 's/ \[[0-9.]*m\{0,1\}s\]$//' | LC_ALL=C sort -u)"
    [ -n "$names" ] || names="(shard ${shard} 沒有印出失敗的測試名：逾時或整個程序掛掉)"
    mkdir -p "$(dirname "$flake_log")" 2>/dev/null || return 0
    while IFS= read -r name; do
        printf '%s\t%s\t%s\t%s\n' "$now" "$iso" "$shard" "$name" >> "$flake_log" 2>/dev/null || return 0
        seen="$(awk -F '\t' -v since="$((now - flake_days * 86400))" -v name="$name" '$1 >= since && $4 == name { n++ } END { print n + 0 }' "$flake_log" 2>/dev/null)"
        printf '!! flake：%s（shard %s；近 %s 天第 %s 次，紀錄在 %s）\n' "$name" "$shard" "$flake_days" "${seen:-1}" "$flake_log" >&2
        if [ "$flake_fail_after" -gt 0 ] && [ "${seen:-1}" -ge "$flake_fail_after" ]; then flaky+=("$name"); fi
    done <<<"$names"
    if [ "$(wc -l < "$flake_log" 2>/dev/null || echo 0)" -gt 2000 ]; then
        tail -n 1000 "$flake_log" > "$flake_log.tmp" 2>/dev/null && mv "$flake_log.tmp" "$flake_log"
    fi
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
    if capped "$tmp/$i.mem" bun test --shard="$i/$n" "$@" > "$tmp/$i.retry.log" 2>&1; then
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
